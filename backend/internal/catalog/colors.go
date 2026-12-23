package catalog

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// ItemColor 是服务项目归到的颜色类别和这个归类是否有把握。
type ItemColor struct {
	ItemID uuid.UUID `json:"item_id"`
	Color  string    `json:"color" enum:"cut,dye,perm,care" doc:"店里选过的颜色类别，没选过时按类别名和项目名推断"`
	Sure   bool      `json:"sure" doc:"店里选过或推断有把握为 true；为 false 时建议店里确认"`
}

// ItemColorList 是本店全部服务项目的颜色类别。
type ItemColorList struct {
	Items []ItemColor `json:"items"`
}

// ItemBasicsInput 是一个项目要改的时长和颜色类别；不填的不改。
type ItemBasicsInput struct {
	DurationMinutes *int      `json:"duration_minutes,omitempty" minimum:"0" maximum:"600" doc:"一次服务的分钟数，不填为不改"`
	Color           *string   `json:"color,omitempty" enum:"cut,dye,perm,care" doc:"颜色类别，不填为不改；只能给服务项目设置"`
	ID              uuid.UUID `json:"id"`
}

// SetItemBasicsInput 一次改多个项目的时长和颜色类别。
type SetItemBasicsInput struct {
	Items []ItemBasicsInput `json:"items" minItems:"1" maxItems:"500"`
}

type colorOrder struct {
	name string
	re   *regexp.Regexp
}

// 顺序即不确定时的取舍顺序：烫、染、剪，护理单列（含护理即护理）。
var (
	careRe     = regexp.MustCompile(`护理|护发|发膜|头皮|养发|头疗|(?i:SPA)|修护`)
	colorRules = []colorOrder{
		{"perm", regexp.MustCompile(`烫|拉直|矫正`)},
		{"dye", regexp.MustCompile(`染|漂|挑色|洗色`)},
		{"cut", regexp.MustCompile(`剪|吹|造型`)},
	}
)

func hits(text string) []string {
	var out []string
	for _, c := range colorRules {
		if c.re.MatchString(text) {
			out = append(out, c.name)
		}
	}
	if careRe.MatchString(text) {
		out = append(out, "care")
	}
	return out
}

// colorOf 给服务项目定颜色类别；sure 为 false 表示是猜的。
func colorOf(chosen *string, category, name string) (color string, sure bool) {
	if chosen != nil {
		return *chosen, true
	}
	candidates := []string{"perm", "dye", "cut", "care"}
	if byCategory := hits(category); len(byCategory) == 1 {
		return byCategory[0], true
	} else if len(byCategory) > 1 {
		candidates = byCategory
	}
	var matched []string
	for _, c := range hits(name) {
		if slices.Contains(candidates, c) {
			matched = append(matched, c)
		}
	}
	switch {
	case slices.Contains(matched, "care"):
		return "care", true
	case len(matched) == 1:
		return matched[0], true
	case len(matched) > 1:
		for _, c := range []string{"perm", "dye", "cut"} {
			if slices.Contains(matched, c) {
				return c, false
			}
		}
	}
	if len(candidates) == 4 {
		return "cut", false
	}
	return candidates[0], false
}

func registerColors(r *ops.Registry) {
	ops.Register(r, ops.Operation[ListItemsInput, ItemColorList]{
		Name: "list_item_colors", Summary: "列出本店全部服务项目的颜色类别（剪、染、烫、护理）及归类是否有把握", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone,
		Handle: func(ctx context.Context, env ops.Env, _ *ListItemsInput) (*ItemColorList, error) {
			return itemColors(ctx, env)
		},
	})
	ops.Register(r, ops.Operation[SetItemBasicsInput, ItemColorList]{
		Name: "set_item_basics", Summary: "批量设置服务项目的时长和颜色类别，整批同成功或同失败", Kind: ops.Write,
		Permission: perm.SettingsManage, AI: ops.AINone, Handle: setItemBasics,
	})
}

func itemColors(ctx context.Context, env ops.Env) (*ItemColorList, error) {
	rows, err := env.Q.ListServiceItemColors(ctx, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	out := &ItemColorList{Items: make([]ItemColor, 0, len(rows))}
	for _, row := range rows {
		category := ""
		if row.CategoryName != nil {
			category = *row.CategoryName
		}
		color, sure := colorOf(row.Color, category, row.Name)
		out.Items = append(out.Items, ItemColor{ItemID: row.ID, Color: color, Sure: sure})
	}
	return out, nil
}

type basicsSnapshot struct {
	Name            string  `json:"name"`
	Color           *string `json:"color"`
	DurationMinutes int     `json:"duration_minutes"`
}

func setItemBasics(ctx context.Context, env ops.Env, in *SetItemBasicsInput) (*ItemColorList, error) {
	seen := map[uuid.UUID]bool{}
	for _, it := range in.Items {
		if seen[it.ID] {
			return nil, ops.Rule("项目重复")
		}
		seen[it.ID] = true
	}
	sorted := slices.Clone(in.Items)
	slices.SortFunc(sorted, func(a, b ItemBasicsInput) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	rows := make([]dbgen.Item, len(sorted))
	for i, it := range sorted {
		row, err := env.Q.LockItem(ctx, dbgen.LockItemParams{StoreID: env.Caller.StoreID, ID: it.ID})
		if err != nil {
			return nil, rowError(err)
		}
		if it.Color != nil && row.Kind != "service" {
			return nil, ops.Rule("只有服务项目能设置颜色类别：" + row.Name)
		}
		rows[i] = row
	}
	for i, it := range sorted {
		row := rows[i]
		duration, color := row.DurationMinutes, row.Color
		if it.DurationMinutes != nil {
			duration = int32(*it.DurationMinutes)
		}
		if it.Color != nil {
			color = it.Color
		}
		if duration == row.DurationMinutes && (color == nil) == (row.Color == nil) && (color == nil || *color == *row.Color) {
			continue
		}
		if _, err := env.Q.SetItemBasics(ctx, dbgen.SetItemBasicsParams{StoreID: env.Caller.StoreID, ID: row.ID, DurationMinutes: duration, Color: color}); err != nil {
			return nil, err
		}
		before := basicsSnapshot{Name: row.Name, Color: row.Color, DurationMinutes: int(row.DurationMinutes)}
		after := basicsSnapshot{Name: row.Name, Color: color, DurationMinutes: int(duration)}
		if err := audit.Record(ctx, env, "set_item_basics", audit.ItemTarget(row.ID), before, after); err != nil {
			return nil, err
		}
	}
	return itemColors(ctx, env)
}
