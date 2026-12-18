package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
	modernsqlite "modernc.org/sqlite"
)

type failingSQLiteConnector struct {
	connectErr, pingErr error
}

func (c *failingSQLiteConnector) Driver() driver.Driver { return &modernsqlite.Driver{} }

func (c *failingSQLiteConnector) Connect(context.Context) (driver.Conn, error) {
	if c.connectErr != nil {
		return nil, c.connectErr
	}
	conn, err := c.Driver().Open(":memory:")
	if err != nil {
		return nil, err
	}
	return pingSQLiteConn{Conn: conn, connector: c}, nil
}

type pingSQLiteConn struct {
	driver.Conn
	connector *failingSQLiteConnector
}

func (c pingSQLiteConn) Ping(context.Context) error { return c.connector.pingErr }

var _ = Describe("borrowed SQLite pool", func() {
	DescribeTable("remains usable after GORM initialization fails",
		func(fail func(*failingSQLiteConnector, error)) {
			connector := &failingSQLiteConnector{}
			pool := sql.OpenDB(connector)
			DeferCleanup(pool.Close)
			failure := errors.New("temporary connection failure")
			fail(connector, failure)
			_, err := NewSQLiteGorm(pool)
			Expect(err).To(MatchError(failure))

			fail(connector, nil)
			database, err := NewSQLiteGorm(pool)
			Expect(err).NotTo(HaveOccurred())
			Expect(database.DB()).To(BeIdenticalTo(pool))
			Expect(database.Exec("CREATE TABLE entries (value TEXT)").Error).To(Succeed())
			Expect(database.Transaction(func(tx *gorm.DB) error {
				return tx.Exec("INSERT INTO entries VALUES (?)", "stored").Error
			})).To(Succeed())
			var value string
			Expect(pool.QueryRow("SELECT value FROM entries").Scan(&value)).To(Succeed())
			Expect(value).To(Equal("stored"))
		},
		Entry("while reading the SQLite version", func(c *failingSQLiteConnector, err error) { c.connectErr = err }),
		Entry("while pinging the pool", func(c *failingSQLiteConnector, err error) { c.pingErr = err }),
	)
})
