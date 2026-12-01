package workspace

import (
	"good-review-master/speech"
	"good-review-master/state"
)

// sendLedger 把 router 的发送台账接口落到本工作空间的 state.Scope 上。
type sendLedger struct {
	scope *state.Scope
}

func (l sendLedger) LoadMany(actionIDs []string) (map[string]speech.LedgerEntry, error) {
	out := make(map[string]speech.LedgerEntry, len(actionIDs))
	if l.scope == nil {
		return out, nil
	}
	records, err := l.scope.LoadSendRecords(actionIDs)
	if err != nil {
		return out, err
	}
	for id, record := range records {
		out[id] = speech.LedgerEntry{
			ActionID: record.ActionID, MessageID: record.MessageID,
			Text: record.Text, Sent: record.Sent, SendOK: record.SendOK,
		}
	}
	return out, nil
}

func (l sendLedger) MarkMany(entries []speech.LedgerEntry) {
	if l.scope == nil || len(entries) == 0 {
		return
	}
	records := make([]state.SendRecord, 0, len(entries))
	for _, entry := range entries {
		records = append(records, state.SendRecord{
			ActionID: entry.ActionID, MessageID: entry.MessageID,
			Text: entry.Text, Sent: entry.Sent, SendOK: entry.SendOK,
		})
	}
	l.scope.MarkSends(records)
}
