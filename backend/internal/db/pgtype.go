package db

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Date 把 Go 时间构造成有效的 pgtype.Date。
func Date(t time.Time) pgtype.Date { return pgtype.Date{Time: t, Valid: true} }

// Timestamptz 把 Go 时间构造成有效的 pgtype.Timestamptz。
func Timestamptz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
