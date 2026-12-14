package rotation

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// 一个员工在一个队列的一段服务。点客时没选单的名额才能按开单时间认领；
// 选了单的即使开得早、后来换了员工或并了单，也只由对应的单结清。
type servingLinks struct {
	orders         map[uuid.UUID]bool // 已关联的单；值为 true 表示还在等这单结账
	firstOrder     *uuid.UUID
	lastServed     *uuid.UUID
	firstServed    bool
	linkedParallel bool
	unlinked       int32
	pending        int32
}

// 调用者已先锁队列。结账先把当前单标成 paid，处理本次轮牌时仍要算上它。
func loadServingLinks(ctx context.Context, env ops.Env, turnID *uuid.UUID, checking uuid.UUID) (map[uuid.UUID]*servingLinks, error) {
	rows, err := env.Q.ListServingRotationLinks(ctx, dbgen.ListServingRotationLinksParams{StoreID: env.Caller.StoreID, TurnID: turnID})
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]*servingLinks)
	for _, row := range rows {
		links := out[row.TurnID]
		if links == nil {
			links = &servingLinks{orders: make(map[uuid.UUID]bool)}
			out[row.TurnID] = links
		}
		if row.Kind == "advance_parallel" {
			// 已关联的单按订单状态去掉；只给没关联过单的接客扣名额。
			if row.OrderID != nil {
				links.lastServed = row.OrderID
				if links.firstOrder != nil && *links.firstOrder == *row.OrderID {
					links.firstServed = true
				}
				if _, known := links.orders[*row.OrderID]; !known && links.unlinked > 0 {
					links.unlinked--
					links.pending--
				}
			}
			continue
		}
		if row.Kind == "assign" {
			links.firstOrder = row.OrderID
		}
		if row.OrderID == nil {
			links.unlinked++
			links.pending++
			continue
		}
		if row.Kind == "assign_parallel" {
			links.linkedParallel = true
		}
		id := *row.OrderID
		if _, known := links.orders[id]; known {
			continue
		}
		links.orders[id] = row.OrderStatus == "open" || id == checking
		if links.orders[id] {
			links.pending++
		}
	}
	return out, nil
}

// MergeServingOrders 在合并挂单的事务里改挂首单，同一人多张已关联的单合成一张后只等一次结账。
func MergeServingOrders(ctx context.Context, env ops.Env, kept uuid.UUID, merged []uuid.UUID) error {
	if _, err := env.Q.LockAllRotationQueues(ctx, env.Caller.StoreID); err != nil {
		return err
	}
	links, err := loadServingLinks(ctx, env, nil, uuid.Nil)
	if err != nil {
		return err
	}
	var duplicates []uuid.UUID
	for turnID, group := range links {
		found := group.orders[kept]
		for _, id := range merged {
			if !group.orders[id] {
				continue
			}
			if found {
				duplicates = append(duplicates, turnID)
			}
			found = true
		}
	}
	return env.Q.MoveMergedRotationTurns(ctx, dbgen.MoveMergedRotationTurnsParams{
		StoreID: env.Caller.StoreID, KeptID: kept, MergedOrderIds: merged, Duplicates: duplicates,
	})
}
