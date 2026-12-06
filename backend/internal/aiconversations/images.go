package aiconversations

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// ImagePath 是读数据分析图的接口路径（#556，ADR-0016）：:id 是会话编号，:image_id 是图编号。
const ImagePath = "/api/ai/conversations/:id/images/:image_id"

// ConversationImage 是会话里 AI 数据分析画的一张图（图本身用 ImagePath 取）。
type ConversationImage struct {
	ID        uuid.UUID `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
}

// RegisterImages 挂上读图接口：GET ImagePath，Authorization: Bearer 鉴权（和业务操作同一套），返回 image/png。
// 只有会话本人能读；别人的图、别的会话里的图和不存在的图一样返回 404。
func RegisterImages(e *echo.Echo, pool *pgxpool.Pool) {
	e.GET(ImagePath, imageHandler(pool))
}

func imageHandler(pool *pgxpool.Pool) echo.HandlerFunc {
	return func(c *echo.Context) error {
		caller, ok := ops.CallerFrom(c.Request().Context())
		if !ok || caller.StaffID == uuid.Nil {
			return c.JSON(http.StatusUnauthorized, map[string]string{"detail": "unauthenticated"})
		}
		conversationID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			return c.JSON(http.StatusNotFound, map[string]string{"detail": "not found"})
		}
		imageID, err := uuid.Parse(c.Param("image_id"))
		if err != nil {
			return c.JSON(http.StatusNotFound, map[string]string{"detail": "not found"})
		}
		var png []byte
		err = db.InTenantReadOnly(c.Request().Context(), pool, caller.TenantID, func(q *dbgen.Queries) error {
			row, err := q.GetAIAnalysisImage(c.Request().Context(), dbgen.GetAIAnalysisImageParams{
				StoreID: caller.StoreID, StaffID: caller.StaffID, ConversationID: conversationID, ID: imageID,
			})
			png = row.Png
			return err
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return c.JSON(http.StatusNotFound, map[string]string{"detail": "not found"})
		}
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"detail": "internal error"})
		}
		header := c.Response().Header()
		header.Set("Cache-Control", "private, max-age=3600")
		header.Set("X-Content-Type-Options", "nosniff")
		return c.Blob(http.StatusOK, "image/png", png)
	}
}
