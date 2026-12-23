package sqlactivity

import (
	"fmt"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
)

// Pretty renders the session's request in full, then tempdb, its transactions
// per database, the logs of those databases and whether it is rolling back.
func (d SessionDetail) Pretty() api.Text {
	t := clicky.Text("")
	if d.Rollback {
		t = t.Append("Rolling back", "text-red-500 font-bold").NewLine()
	}
	t = t.Add(d.Sample.PrettyFull()).NewLine().Append("TempDB", "font-bold").NewLine().Add(clicky.Map(map[string]any{
		"User objects":     signedBytes(d.TempDB.UserObjectBytes),
		"Internal objects": signedBytes(d.TempDB.InternalObjectBytes),
		"Total":            signedBytes(d.TempDB.TotalBytes),
	})).NewLine().Append("Transactions", "font-bold")
	for _, tx := range d.Transactions {
		t = t.NewLine().Add(tx.Pretty())
	}
	t = t.NewLine().Append("Transaction logs", "font-bold")
	for _, log := range d.Logs {
		t = t.NewLine().Add(log.Pretty())
	}
	return t
}

// signedBytes humanizes a byte count that can read negative, which
// HumanizeBytes would wrap to exabytes.
func signedBytes(value int64) api.Textable {
	if value < 0 {
		return clicky.Text("-").Add(api.HumanizeBytes(-value))
	}
	return api.HumanizeBytes(value)
}

func (tx SessionTransaction) Pretty() api.Text {
	t := clicky.Text(tx.Database, "text-blue-500").Space().Append(fmt.Sprintf("#%s", tx.TransactionID), "text-muted").
		Space().Append(tx.Name).Space().Append(tx.State, "text-orange-500").Space().Append(tx.DatabaseState, "text-muted")
	if !tx.BeganAt.IsZero() {
		t = t.Space().Append("began "+tx.BeganAt.Format("2006-01-02 15:04:05"), "text-muted")
	}
	return t.Space().Append("log used").Space().Add(api.HumanizeBytes(tx.LogBytesUsed)).
		Space().Append("reserved").Space().Add(api.HumanizeBytes(tx.LogBytesReserved)).
		Space().Add(api.HumanNumber(tx.LogRecords)).Space().Append("records", "text-muted")
}

func (l DatabaseLog) Pretty() api.Text {
	return clicky.Text(l.Database, "text-blue-500").Space().Append(l.RecoveryModel, "text-muted").
		Space().Append("reuse wait " + l.LogReuseWait).Space().Append("used").Space().Add(bytesReading(l.LogUsedBytes)).
		Space().Append("of").Space().Add(bytesReading(l.LogSizeBytes))
}
