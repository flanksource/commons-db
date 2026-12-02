// Tests that a fresh apply adds a foreign key only after the table it references exists, when the
// planner adds the foreign keys after the tables because they form a cycle.
package migrate_test

import (
	"testing"
	"testing/fstest"

	"github.com/flanksource/commons-db/dbtest"
	"github.com/flanksource/commons-db/migrate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// referenceCycleHCL is two tables that reference each other, as Captain's sessions and prompt runs
// do. The planner creates both tables, then adds their foreign keys. Planned by sqlglot-go before
// v1.6.3, the foreign key of the table that sorts first was added before the other table existed:
//
//	apply 4 schema changes in 4 units: unit …: op ["add","table","public","authors",""]#alter:
//	pq: relation "public.books" does not exist (42P01)
const referenceCycleHCL = `
schema "public" {}
table "authors" {
  schema = schema.public
  column "id" {
    null = false
    type = uuid
  }
  column "latest_book_id" {
    null = true
    type = uuid
  }
  primary_key {
    columns = [column.id]
  }
  foreign_key "authors_latest_book_fkey" {
    columns     = [column.latest_book_id]
    ref_columns = [table.books.column.id]
    on_delete   = SET_NULL
  }
}
table "books" {
  schema = schema.public
  column "id" {
    null = false
    type = uuid
  }
  column "author_id" {
    null = false
    type = uuid
  }
  primary_key {
    columns = [column.id]
  }
  foreign_key "books_author_fkey" {
    columns     = [column.author_id]
    ref_columns = [table.authors.column.id]
    on_delete   = CASCADE
  }
}
`

func TestApplyCreatesTablesThatReferenceEachOther(t *testing.T) {
	handle := dbtest.ForT(t, dbtest.Options{Name: "reference_cycle"})
	filesystem := fstest.MapFS{"schema.hcl": &fstest.MapFile{Data: []byte(referenceCycleHCL)}}

	require.NoError(t, migrate.Apply(t.Context(), handle.DSN(), filesystem, migrate.WithName("reference_cycle")))
	rows, err := handle.SQL().Query(`SELECT conname, confrelid::regclass::text FROM pg_constraint WHERE contype = 'f' ORDER BY conname`)
	require.NoError(t, err)
	defer rows.Close()
	references := map[string]string{}
	for rows.Next() {
		var name, table string
		require.NoError(t, rows.Scan(&name, &table))
		references[name] = table
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]string{"authors_latest_book_fkey": "books", "books_author_fkey": "authors"}, references)
}
