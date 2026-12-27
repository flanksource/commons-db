package sessions

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore/recordresults"
	"github.com/flanksource/commons-db/tracing"
	"github.com/flanksource/commons-db/tracing/sqlserver/xesession"
	"github.com/flanksource/commons-db/tracing/sqlserver/xevent"
)

// oneStatement captures one statement, then runs until it is stopped.
type oneStatement struct{}

func (oneStatement) Params() xevent.Params { return xevent.Params{} }

func (oneStatement) Schema() recordresults.ResultType[xesession.EventRow] {
	return recordresults.ResultType[xesession.EventRow]{Title: "SQL Server events", TimeColumn: "timestamp"}
}

func (oneStatement) Handle(ctx dbcontext.Context, params xevent.Params, records tracing.Emitter[xesession.EventRow], _ tracing.Records[xesession.EventRow]) error {
	if err := records.Emit(ctx, xesession.EventRow{Name: "rpc_completed", Timestamp: time.Now().UTC(), SQL: "SELECT 1", Database: params.Databases[0]}); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

var _ = ginkgo.Describe("connection traces", func() {
	ginkgo.It("records a connection's trace, readable by its id once it has ended", func() {
		conn := models.Connection{ID: uuid.New(), Name: "warehouse", Type: models.ConnectionTypeSQLServer}
		h := newTraceHarness(func(kinds *tracing.Kinds) {
			Expect(kinds.RegisterKind(xesession.RowKind, tracing.NewHandler[xevent.Params, xesession.EventRow](oneStatement{}, tracing.Capabilities{Live: true}))).To(Succeed())
		})
		h.handler.ctx = h.handler.ctx.WithConnectionResolver(func(dbcontext.Context, string) (*models.Connection, error) { return &conn, nil })

		response := h.do(http.MethodPost, "/api/v1/connection/"+conn.ID.String()+"/trace/sessions", `{"database": "sales", "minDuration": "100ms", "duration": "1m"}`)
		Expect(response.Code).To(Equal(http.StatusCreated), response.Body.String())
		var info query.SessionInfo
		Expect(json.Unmarshal(response.Body.Bytes(), &info)).To(Succeed())
		Expect(info.Profile).To(Equal(connectionTraceProfile(conn.ID)))
		Expect(info.Principal).To(Equal("tester"))
		Expect(info.Labels).To(HaveKeyWithValue("connection", conn.ID.String()))

		session, _ := h.registry.Get(info.ID)
		Eventually(func() int64 { return session.Snapshot().EventCount }).WithTimeout(5 * time.Second).Should(Equal(int64(1)))
		Expect(h.do(http.MethodPost, "/api/v1/sessions/"+info.ID+"/stop", "").Code).To(Equal(http.StatusOK))
		Eventually(session.Done()).WithTimeout(10 * time.Second).Should(BeClosed())

		events := h.do(http.MethodGet, "/api/v1/sessions/"+info.ID+"/events?format=ndjson", "")
		Expect(events.Code).To(Equal(http.StatusOK), events.Body.String())
		var event struct{ Row xesession.EventRow }
		Expect(json.Unmarshal(events.Body.Bytes(), &event)).To(Succeed())
		Expect(event.Row).To(And(HaveField("SQL", "SELECT 1"), HaveField("Database", "sales")))
	})

	ginkgo.It("asks for a capture the SQL Server kind accepts", func() {
		request, err := connectionTraceInput{Database: "sales", Events: []string{"rpc_completed"}, MinDuration: "100ms"}.
			startRequest(uuid.New(), "connection://warehouse", time.Minute)
		Expect(err).NotTo(HaveOccurred())
		Expect(xevent.Kind().ValidateParams(request.Params)).To(Succeed())
	})
})

var _ = ginkgo.Describe("connection trace provider options", func() {
	ginkgo.It("scopes to the database the form named, as a database pattern", func() {
		options := connectionTraceInput{Database: " warehouse ", Users: []string{"svc"}}.providerOptions("trace")

		Expect(options).To(HaveKeyWithValue("databases", []string{"warehouse"}))
		Expect(options).To(HaveKeyWithValue("sessionName", "trace"))
		Expect(options).To(HaveKeyWithValue("users", []string{"svc"}))
		Expect(options).NotTo(HaveKey("database"))
	})

	ginkgo.It("leaves the scope to the connection's own database when the form names none", func() {
		options := connectionTraceInput{Database: "  "}.providerOptions("trace")

		Expect(options).NotTo(HaveKey("databases"))
	})
})
