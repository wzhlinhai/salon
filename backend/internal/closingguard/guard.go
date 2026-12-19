// Package closingguard 保留门店封账进度的只读查询（SealedThrough）；封账写入的保护统一走 postingguard（#710）。
package closingguard

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/postingguard"
)

// SealedThrough 读取门店当前封账到哪一天；从未封账返回 nil。写入保护与预览检查见 postingguard。
func SealedThrough(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID) (*time.Time, error) {
	return postingguard.SealedThrough(ctx, q, storeID)
}
