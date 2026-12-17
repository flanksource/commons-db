package db

import (
	"database/sql"
	"errors"
	"fmt"

	gormsqlite "github.com/flanksource/commons-db/internal/gormsqlite"
	"github.com/flanksource/commons-db/otel"
	"gorm.io/gorm"
)

// NewSQLiteGorm binds GORM to an existing SQLite pool. The caller owns the pool.
func NewSQLiteGorm(pool *sql.DB) (*gorm.DB, error) {
	if pool == nil {
		return nil, errors.New("nil SQLite pool")
	}
	database, err := gorm.Open(gormsqlite.Dialector{Conn: pool}, DefaultGormConfig())
	if err != nil {
		return nil, err
	}
	if err := database.Use(otel.NewPlugin()); err != nil {
		return nil, fmt.Errorf("initialize SQLite tracing: %w", err)
	}
	return database, nil
}
