package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

// 回写和入库的二次扫描（工单 #637）：审核填的自由文本（改写后的问题、期望答案、关键词、备注、期望调用的参数）是人或子代理写的，
// 抽样时的去标识管不到它们。这里拦下手机号、本店顾客和员工的姓名、线上的编号（UUID），拒绝并说明是哪个字段。

type reviewField struct{ name, text string }

var uuidInText = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// reviewTextProblems 返回每个有问题的字段和原因，空表示干净。
func reviewTextProblems(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, fields []reviewField) ([]string, error) {
	var texts []string
	for _, f := range fields {
		texts = append(texts, f.text)
	}
	body := strings.Join(texts, "\n")
	customers, err := q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: storeID, Body: body})
	if err != nil {
		return nil, err
	}
	aliased, err := q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: storeID, Body: body})
	if err != nil {
		return nil, err
	}
	staff, err := q.ListStaffNames(ctx, storeID)
	if err != nil {
		return nil, err
	}
	customerSpellings := make([]string, 0, len(customers)+len(aliased))
	for _, c := range customers {
		if c.Name != nil {
			customerSpellings = append(customerSpellings, *c.Name)
		}
	}
	for _, a := range aliased {
		customerSpellings = append(customerSpellings, a.Alias)
	}
	var problems []string
	for _, f := range fields {
		if f.text == "" {
			continue
		}
		if privacy.MaskPhonesInText(f.text) != f.text {
			problems = append(problems, fmt.Sprintf("%s含手机号：要去掉", f.name))
		}
		if uuidInText.MatchString(f.text) {
			problems = append(problems, fmt.Sprintf("%s含线上的编号（UUID）：不要把顾客、员工等编号带进用例", f.name))
		}
		for _, spelling := range customerSpellings {
			if ai.NameInText(f.text, spelling) {
				problems = append(problems, fmt.Sprintf("%s含本店顾客姓名：换成「顾客A」这样的代号", f.name))
				break
			}
		}
		for _, spelling := range staff {
			if ai.NameInText(f.text, spelling) {
				problems = append(problems, fmt.Sprintf("%s含本店员工姓名或别名：换成「员工A」这样的代号", f.name))
				break
			}
		}
	}
	return problems, nil
}

func jsonText(raw json.RawMessage) string {
	if string(raw) == "[]" {
		return ""
	}
	return string(raw)
}

// reviewFieldsOf 是一条用例里审核填的、会进用例文件或库里的自由文本字段。
func reviewFieldsOf(question *string, calls json.RawMessage, answer string, contains json.RawMessage, note string) []reviewField {
	fields := []reviewField{
		{"期望工具调用（expected_calls）", jsonText(calls)},
		{"期望答案（expected_answer）", answer},
		{"答案关键词（answer_contains）", jsonText(contains)},
		{"审核备注（note）", note},
	}
	if question != nil {
		fields = append(fields, reviewField{"改写后的问题（review_question）", *question})
	}
	return fields
}
