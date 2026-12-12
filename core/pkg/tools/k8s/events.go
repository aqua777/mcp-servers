package k8s

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Column names that make a Table event-shaped (compared case-insensitively).
const (
	eventColLastSeen  = "last seen"
	eventColType      = "type"
	eventColReason    = "reason"
	eventColObject    = "object"
	eventColMessage   = "message"
	eventColFirstSeen = "first seen"
	eventColCount     = "count"
)

// unknownAge is the Last Seen / First Seen text of a group without a
// parsable age.
const unknownAge = "<unknown>"

// eventKey is the group key shared by the Table and the typed collapse
// (E-rules): subobject and source are not part of it. Typed events of one
// object leave Object empty.
type eventKey struct {
	Namespace, Type, Reason, Object, Message string
}

// eventCount is the count of one event: n, but a non-positive value counts
// as 1.
func eventCount(n int64) int64 {
	if n < 1 {
		return 1
	}
	return n
}

// cellCount converts a Table Count cell to an event count: an integer
// (int, int32, int64, integral float64 or numeric string) counts as itself;
// anything else counts as 1; non-positive values count as 1.
func cellCount(cell any) int64 {
	switch c := cell.(type) {
	case int:
		return eventCount(int64(c))
	case int32:
		return eventCount(int64(c))
	case int64:
		return eventCount(c)
	case float64:
		if c == math.Trunc(c) && math.Abs(c) < math.MaxInt64 {
			return eventCount(int64(c))
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(c), 10, 64); err == nil {
			return eventCount(n)
		}
	}
	return 1
}

// eventColumns returns the lower-cased column name to index map of the Table
// (first occurrence wins).
func eventColumns(table *metav1.Table) map[string]int {
	idx := make(map[string]int, len(table.ColumnDefinitions))
	for i, c := range table.ColumnDefinitions {
		name := strings.ToLower(c.Name)
		if _, dup := idx[name]; !dup {
			idx[name] = i
		}
	}
	return idx
}

// isEventTable reports whether the Table has all of these columns
// (case-insensitive): Last Seen, Type, Reason, Object, Message, First Seen,
// Count. It looks at column names only; it does not look at the resource.
func isEventTable(table *metav1.Table) bool {
	idx := eventColumns(table)
	for _, name := range []string{eventColLastSeen, eventColType, eventColReason, eventColObject, eventColMessage, eventColFirstSeen, eventColCount} {
		if _, ok := idx[name]; !ok {
			return false
		}
	}
	return true
}

// tableGroup is one merged group of Table rows.
type tableGroup struct {
	row                 metav1.TableRow // first member, cells copied
	count               int64
	lastAge, firstAge   time.Duration
	lastText, firstText string // original age texts; empty until one parsed
}

// CollapseEventTable returns a new Table in which rows with the same group key
// (E-rules) are merged into one row.
//
// If the Table is not event-shaped the same pointer is returned unchanged.
// Otherwise: the merged row keeps the first member's cells and row object
// (PartialObjectMetadata), with Count replaced by the int64 sum, Last Seen by
// the smallest parsable age text and First Seen by the largest (E-rules). The
// columns First Seen and Count are copied with Priority 0 so that
// TableToTSV at standard shows them. They are then moved to sit immediately
// before Message, keeping the relative order of all other columns, and every
// row's cells move with them (resulting standard columns: LAST SEEN, TYPE,
// REASON, OBJECT, FIRST SEEN, COUNT, MESSAGE). The input Table is not
// modified. Continue and other metadata are copied.
//
// Args:
//
//	table: Table returned by TableClient.List; must not be nil
//
// Returns:
//
//	the collapsed Table, or the input pointer when not event-shaped
//
// Raises:
//
//	error: table is nil
//	error: a row has fewer cells than the Table has columns (message names the row index)
func CollapseEventTable(table *metav1.Table) (*metav1.Table, error) {
	if table == nil {
		return nil, fmt.Errorf("events: table is nil")
	}
	if !isEventTable(table) {
		return table, nil
	}
	cols := eventColumns(table)
	groups := make([]*tableGroup, 0, len(table.Rows))
	byKey := make(map[eventKey]*tableGroup, len(table.Rows))
	for i, row := range table.Rows {
		if len(row.Cells) < len(table.ColumnDefinitions) {
			return nil, fmt.Errorf("events: row %d has %d cells, table has %d columns", i, len(row.Cells), len(table.ColumnDefinitions))
		}
		key := tableEventKey(row, cols)
		g, ok := byKey[key]
		if !ok {
			g = &tableGroup{row: row}
			g.row.Cells = append([]any(nil), row.Cells...)
			byKey[key] = g
			groups = append(groups, g)
		}
		g.add(row, cols)
	}

	out := *table
	out.ColumnDefinitions = append([]metav1.TableColumnDefinition(nil), table.ColumnDefinitions...)
	out.ColumnDefinitions[cols[eventColFirstSeen]].Priority = 0
	out.ColumnDefinitions[cols[eventColCount]].Priority = 0
	out.Rows = make([]metav1.TableRow, 0, len(groups))
	for _, g := range groups {
		out.Rows = append(out.Rows, g.merged(cols))
	}
	return permuteColumns(&out, eventColumnOrder(cols, len(out.ColumnDefinitions)))
}

// eventColumnOrder returns the permutation of column indexes that places First
// Seen and Count (in that order) immediately before Message and keeps every
// other column in its original relative order.
//
// Args:
//
//	cols: eventColumns(table) of an event-shaped Table
//	width: number of columns of the Table
//
// Returns:
//
//	order, where order[i] is the original index of the column placed at i;
//	len(order) == width
func eventColumnOrder(cols map[string]int, width int) []int {
	first, count, message := cols[eventColFirstSeen], cols[eventColCount], cols[eventColMessage]
	order := make([]int, 0, width)
	for i := 0; i < width; i++ {
		switch i {
		case first, count:
		case message:
			order = append(order, first, count, message)
		default:
			order = append(order, i)
		}
	}
	return order
}

// permuteColumns returns a copy of the Table whose column definitions and the
// first len(order) cells of every row follow order. Cells beyond len(order)
// keep their position after the permuted ones. The input is not modified.
//
// Args:
//
//	table: Table whose rows each have at least len(order) cells; must not be nil
//	order: permutation from eventColumnOrder
//
// Returns:
//
//	the permuted Table
//
// Raises:
//
//	error: table is nil
//	error: order is not a permutation of 0..len(order)-1
//	error: a row has fewer cells than len(order) (message names the row index)
func permuteColumns(table *metav1.Table, order []int) (*metav1.Table, error) {
	if table == nil {
		return nil, fmt.Errorf("events: table is nil")
	}
	seen := make([]bool, len(order))
	for _, from := range order {
		if from < 0 || from >= len(order) || seen[from] {
			return nil, fmt.Errorf("events: column order %v is not a permutation of 0..%d", order, len(order)-1)
		}
		seen[from] = true
	}
	out := *table
	if len(table.ColumnDefinitions) >= len(order) {
		out.ColumnDefinitions = make([]metav1.TableColumnDefinition, len(table.ColumnDefinitions))
		copy(out.ColumnDefinitions, table.ColumnDefinitions)
		for i, from := range order {
			out.ColumnDefinitions[i] = table.ColumnDefinitions[from]
		}
	}
	out.Rows = make([]metav1.TableRow, len(table.Rows))
	for r, row := range table.Rows {
		if len(row.Cells) < len(order) {
			return nil, fmt.Errorf("events: row %d has %d cells, order needs %d", r, len(row.Cells), len(order))
		}
		cells := make([]any, len(row.Cells))
		copy(cells, row.Cells)
		for i, from := range order {
			cells[i] = row.Cells[from]
		}
		row.Cells = cells
		out.Rows[r] = row
	}
	return &out, nil
}

// tableEventKey is the group key of a Table row; the namespace comes from the
// row's PartialObjectMetadata when it decodes, else "".
func tableEventKey(row metav1.TableRow, cols map[string]int) eventKey {
	meta, _ := rowMetadata(row)
	return eventKey{
		Namespace: meta.Namespace,
		Type:      cellString(row.Cells[cols[eventColType]]),
		Reason:    cellString(row.Cells[cols[eventColReason]]),
		Object:    cellString(row.Cells[cols[eventColObject]]),
		Message:   cellString(row.Cells[cols[eventColMessage]]),
	}
}

// add folds a member row into the group: count, and the smallest (last seen)
// and largest (first seen) parsable ages.
func (g *tableGroup) add(row metav1.TableRow, cols map[string]int) {
	g.count += cellCount(row.Cells[cols[eventColCount]])
	last := cellString(row.Cells[cols[eventColLastSeen]])
	first := cellString(row.Cells[cols[eventColFirstSeen]])
	if age, ok := parseKubeAge(last); ok && (g.lastText == "" || age < g.lastAge) {
		g.lastAge, g.lastText = age, last
	}
	if age, ok := parseKubeAge(first); ok && (g.firstText == "" || age > g.firstAge) {
		g.firstAge, g.firstText = age, first
	}
}

// merged returns the group row: the first member's cells with Last Seen,
// First Seen and Count replaced.
func (g *tableGroup) merged(cols map[string]int) metav1.TableRow {
	row := g.row
	row.Cells[cols[eventColLastSeen]] = ageOrUnknown(g.lastText)
	row.Cells[cols[eventColFirstSeen]] = ageOrUnknown(g.firstText)
	row.Cells[cols[eventColCount]] = g.count
	return row
}

// ageOrUnknown returns text, or "<unknown>" when no member age parsed.
func ageOrUnknown(text string) string {
	if text == "" {
		return unknownAge
	}
	return text
}

// ageUnits maps the kubectl HumanDuration unit letters to durations
// (1y = 365d).
var ageUnits = map[byte]time.Duration{
	's': time.Second,
	'm': time.Minute,
	'h': time.Hour,
	'd': 24 * time.Hour,
	'y': 365 * 24 * time.Hour,
}

// parseKubeAge parses the age text printed by the API server for Table cells
// (kubectl HumanDuration): "45s", "5m10s", "5m", "2h10m", "3h", "2d4h", "3d",
// "1y200d", "2y". Values are summed with 1y = 365d.
//
// Args:
//
//	text: the cell text
//
// Returns:
//
//	the duration, and true when text parsed; false for "", "<unknown>", negative
//	or malformed text
func parseKubeAge(text string) (time.Duration, bool) {
	if text == "" {
		return 0, false
	}
	var total time.Duration
	for rest := text; rest != ""; {
		end := 0
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}
		if end == 0 || end == len(rest) {
			return 0, false
		}
		unit, ok := ageUnits[rest[end]]
		n, err := strconv.ParseInt(rest[:end], 10, 64)
		if !ok || err != nil || n > int64((math.MaxInt64-total)/unit) {
			return 0, false
		}
		total += time.Duration(n) * unit
		rest = rest[end+1:]
	}
	return total, true
}

// eventGroup is a set of typed events with the same type, reason and message
// (all belong to one object in describe).
type eventGroup struct {
	Type, Reason, Message string
	Count                 int64
	FirstTimestamp        time.Time // oldest FirstTimestamp, else EventTime, of the members; zero when none
	LastTimestamp         time.Time // newest LastTimestamp, else EventTime, of the members; zero when none
	sortTime              time.Time // newest eventTime(member): the existing fallback including creationTimestamp
}

// collapseEvents groups typed events by (namespace, type, reason, message) and
// returns the groups ordered by sortTime ascending (E-rules). The input is
// not modified.
//
// Args:
//
//	items: events in any order; may be empty
//
// Returns:
//
//	the groups; empty (non-nil) slice for no events
func collapseEvents(items []corev1.Event) []eventGroup {
	groups := []eventGroup{}
	byKey := make(map[eventKey]int, len(items))
	for i := range items {
		e := &items[i]
		key := eventKey{Namespace: e.Namespace, Type: e.Type, Reason: e.Reason, Message: e.Message}
		idx, ok := byKey[key]
		if !ok {
			idx = len(groups)
			byKey[key] = idx
			groups = append(groups, eventGroup{Type: e.Type, Reason: e.Reason, Message: e.Message})
		}
		groups[idx].add(e)
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].sortTime.Before(groups[j].sortTime) })
	return groups
}

// add folds a member event into the group.
func (g *eventGroup) add(e *corev1.Event) {
	g.Count += eventCount(int64(e.Count))
	first := timeOr(e.FirstTimestamp.Time, e.EventTime.Time)
	last := timeOr(e.LastTimestamp.Time, e.EventTime.Time)
	if !first.IsZero() && (g.FirstTimestamp.IsZero() || first.Before(g.FirstTimestamp)) {
		g.FirstTimestamp = first
	}
	if last.After(g.LastTimestamp) {
		g.LastTimestamp = last
	}
	if t := eventTime(e); t.After(g.sortTime) {
		g.sortTime = t
	}
}

// timeOr returns primary when it is non-zero, else fallback.
func timeOr(primary, fallback time.Time) time.Time {
	if primary.IsZero() {
		return fallback
	}
	return primary
}

// groupEntry renders a group for describe at standard: type, reason, message,
// count, and firstTimestamp / lastTimestamp (RFC3339, UTC) only when non-zero.
//
// Args:
//
//	g: the group
//
// Returns:
//
//	the entry map
func groupEntry(g eventGroup) map[string]any {
	entry := map[string]any{
		"type":    g.Type,
		"reason":  g.Reason,
		"message": g.Message,
		"count":   g.Count,
	}
	if !g.FirstTimestamp.IsZero() {
		entry["firstTimestamp"] = g.FirstTimestamp.UTC().Format(time.RFC3339)
	}
	if !g.LastTimestamp.IsZero() {
		entry["lastTimestamp"] = g.LastTimestamp.UTC().Format(time.RFC3339)
	}
	return entry
}
