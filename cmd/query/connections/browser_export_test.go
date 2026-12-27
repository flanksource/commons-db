package connections

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/DATA-DOG/go-sqlmock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/xuri/excelize/v2"

	"github.com/flanksource/commons-db/cmd/query/profiles"
	dbconnection "github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons/properties"
	"github.com/google/uuid"
)

var _ = Describe("exporting a console query", func() {
	var server *httptest.Server
	var base string
	var answer *sqlmock.Rows
	var failure error

	BeforeEach(func() {
		failure = nil
		answer = sqlmock.NewRows([]string{"zeta", "alpha", "__cdb_total"}).AddRow(1, "a,b", 2).AddRow(2, "c", 2)
		conn := &models.Connection{ID: uuid.New(), Name: "orders", Type: models.ConnectionTypePostgres, URL: "postgres://db.example.com/orders"}
		handler := newConnectionBrowserHandler("/api/v1", dbcontext.New(), http.NotFoundHandler())
		handler.virtual = onlyConnection{conn}
		handler.openSQLClient = func(context.Context, dbconnection.SQLConnection) (*sql.DB, error) {
			client, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
			Expect(err).NotTo(HaveOccurred())
			mock.MatchExpectationsInOrder(false)
			expected := mock.ExpectQuery(`(?i)limit\s+(1000001|1048576|101)`)
			if failure != nil {
				expected.WillReturnError(failure)
			} else {
				expected.WillReturnRows(answer)
			}
			mock.ExpectClose()
			return client, nil
		}
		server = httptest.NewServer(handler)
		DeferCleanup(server.Close)
		base = server.URL + "/api/v1/connection/" + conn.ID.String() + "/browser/export"
	})

	prepare := func(body string) (*http.Response, string) {
		response, err := http.Post(base, "application/json", bytes.NewBufferString(body))
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = response.Body.Close() }()
		content, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		return response, string(content)
	}
	start := func(body string) string {
		response, content := prepare(body)
		Expect(response.StatusCode).To(Equal(http.StatusOK), content)
		var prepared struct{ ID string }
		Expect(json.Unmarshal([]byte(content), &prepared)).To(Succeed())
		return base + "/" + prepared.ID
	}
	download := func(url string) (*http.Response, []byte, error) {
		response, err := http.Get(url)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = response.Body.Close() }()
		content, err := io.ReadAll(response.Body)
		return response, content, err
	}
	status := func(url string) profiles.ExportStatus {
		_, content, err := download(url + "/status")
		Expect(err).NotTo(HaveOccurred())
		var status profiles.ExportStatus
		Expect(json.Unmarshal(content, &status)).To(Succeed())
		return status
	}

	It("writes every row with the query's own columns in their order", func() {
		url := start(`{"query":"SELECT zeta, alpha FROM t","format":"csv","scope":"all"}`)
		Expect(status(url)).To(Equal(profiles.ExportStatus{State: profiles.ExportWaiting}))
		response, content, err := download(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusOK), string(content))
		Expect(response.Header.Get("Content-Disposition")).To(Equal(`attachment; filename="query-results.csv"`))
		records, err := csv.NewReader(bytes.NewReader(content)).ReadAll()
		Expect(err).NotTo(HaveOccurred())
		Expect(records).To(Equal([][]string{{"zeta", "alpha"}, {"1", "a,b"}, {"2", "c"}}))
		Expect(status(url)).To(Equal(profiles.ExportStatus{State: profiles.ExportDone, Rows: 2}))
	})

	It("downloads an export once", func() {
		url := start(`{"query":"SELECT zeta, alpha FROM t","format":"csv"}`)
		_, _, err := download(url)
		Expect(err).NotTo(HaveOccurred())
		response, _, _ := download(url)
		Expect(response.StatusCode).To(Equal(http.StatusGone))
	})

	It("names the columns of a result without rows", func() {
		answer = sqlmock.NewRows([]string{"zeta", "alpha"})
		_, content, err := download(start(`{"query":"SELECT zeta, alpha FROM t","format":"csv","scope":"all"}`))
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(string(content))).To(Equal("zeta,alpha"))
	})

	It("stops where the server has no more room, and says so", func() {
		properties.Set(profiles.PropertyExportCPU, "10us")
		DeferCleanup(func() { properties.Unset(profiles.PropertyExportCPU) })
		url := start(`{"query":"SELECT zeta, alpha FROM t","format":"csv","scope":"all"}`)
		_, _, err := download(url)
		Expect(err).NotTo(HaveOccurred())
		result := status(url)
		Expect(result.State).To(Equal(profiles.ExportDone))
		Expect(result.Truncated).To(BeTrue())
	})

	It("writes a workbook Excel opens", func() {
		_, content, err := download(start(`{"query":"SELECT zeta, alpha FROM t","format":"excel","scope":"all"}`))
		Expect(err).NotTo(HaveOccurred())
		book, err := excelize.OpenReader(bytes.NewReader(content))
		Expect(err).NotTo(HaveOccurred())
		rows, err := book.GetRows(book.GetSheetName(0))
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(ContainElement([]string{"1", "a,b"}))
	})

	It("answers a query that fails with its reason", func() {
		failure = errors.New("no such table")
		url := start(`{"query":"SELECT zeta, alpha FROM t","format":"csv"}`)
		response, content, err := download(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusUnprocessableEntity))
		Expect(response.Header.Get("Content-Disposition")).To(BeEmpty())
		Expect(string(content)).To(ContainSubstring("no such table"))
		Expect(status(url).State).To(Equal(profiles.ExportFailed))
		Expect(status(url).Error).To(ContainSubstring("no such table"))
	})

	It("drops the connection when rows stop coming partway, so the file does not pass for whole", func() {
		answer = sqlmock.NewRows([]string{"id"})
		for id := range 2000 {
			answer.AddRow(id)
		}
		answer.RowError(1500, errors.New("connection reset"))
		url := start(`{"query":"SELECT id FROM t","format":"csv","scope":"all"}`)
		response, err := http.Get(url)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = response.Body.Close() }()
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		lines := bufio.NewScanner(response.Body)
		read := 0
		for lines.Scan() {
			read++
		}
		Expect(lines.Err()).To(HaveOccurred())
		Expect(read).To(BeNumerically(">", 400))
		Eventually(func() string { return status(url).State }).Should(Equal(profiles.ExportFailed))
		Expect(status(url).Error).To(ContainSubstring("connection reset"))
	})

	DescribeTable("refuses what it must not or cannot write", func(body, problem string) {
		response, content := prepare(body)
		Expect(response.StatusCode).To(Equal(http.StatusBadRequest))
		Expect(content).To(ContainSubstring(problem))
	},
		Entry("a statement that writes", `{"query":"DELETE FROM t","format":"csv"}`, "must only read"),
		Entry("a write behind a WITH", `{"query":"WITH gone AS (DELETE FROM t RETURNING *) SELECT * FROM gone","format":"csv"}`, "must only read"),
		Entry("an unknown format", `{"query":"SELECT 1","format":"docx"}`, "docx"),
		Entry("an unknown scope", `{"query":"SELECT 1","format":"csv","scope":"some"}`, "some"),
		Entry("no query", `{"query":" ","format":"csv"}`, "query is required"),
	)
})
