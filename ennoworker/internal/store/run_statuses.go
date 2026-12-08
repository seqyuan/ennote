package store

import "github.com/seqyuan/ennote/ennoworker/internal/domain"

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
// SQLite also plans a literal list better than a bound parameter list, and
// domain.RunStatusListSQL refuses anything but the constant statuses.
var (
	nonTerminalRunStatusesSQL = domain.RunStatusListSQL(domain.NonTerminalRunStatuses)
	terminalRunStatusesSQL    = domain.RunStatusListSQL(domain.TerminalRunStatuses)
)
