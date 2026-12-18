package db

import (
	"database/sql"
	"errors"
	"fmt"

	gormsqlite "github.com/flanksource/commons-db/internal/gormsqlite"
	"github.com/flanksource/commons-db/otel"
	"gorm.io/gorm"
)

// A borrowed pool must be available for SQL and ping during Open without
// exposing the *sql.DB to GORM's cleanup on failure.
type borrowedSQLitePool struct{ *sql.DB }

// NewSQLiteGorm binds GORM to an existing SQLite pool. The caller owns the pool.
func NewSQLiteGorm(pool *sql.DB) (*gorm.DB, error) {
	if pool == nil {
		return nil, errors.New("nil SQLite pool")
	}
	dialector := &gormsqlite.Dialector{Conn: borrowedSQLitePool{pool}}
	database, err := gorm.Open(dialector, DefaultGormConfig())
	if err != nil {
		return nil, err
	}
	dialector.Conn = pool
	database.ConnPool = pool
	database.Statement.ConnPool = pool
	if err := database.Use(otel.NewPlugin()); err != nil {
		return nil, fmt.Errorf("initialize SQLite tracing: %w", err)
	}
	return database, nil
}
