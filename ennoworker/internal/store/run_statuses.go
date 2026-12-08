package store

import (
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// The Run status vocabulary has one definition — domain.NonTerminalRunStatuses
// and domain.TerminalRunStatuses — and these two fragments are how the SQL in
// this package states it.
//
// They exist because the queries that ask "is this Run still live?" each used to
// spell out their own list and they disagreed: cancellation searched three
// statuses, the child-ownership snapshot five. The cost was a Run parked in
// waiting_children that survived a cancellation its children did not, resumed
// when they settled, and billed for work the user had already stopped.
//
// Statuses are compile-time constants, so inlining them cannot inject anything;
// SQLite also plans the literal list better than a bound parameter list.
var (
	nonTerminalRunStatusesSQL = sqlStringList(domain.NonTerminalRunStatuses)
	terminalRunStatusesSQL    = sqlStringList(domain.TerminalRunStatuses)
)

// sqlStringList renders statuses as a parenthesized SQL literal list, e.g.
// ('queued','running').
func sqlStringList(statuses []domain.RunStatus) string {
	quoted := make([]string, 0, len(statuses))
	for _, status := range statuses {
		quoted = append(quoted, "'"+string(status)+"'")
	}
	return "(" + strings.Join(quoted, ",") + ")"
}
