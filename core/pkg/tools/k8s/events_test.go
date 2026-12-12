package k8s

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type eventsSuite struct{ suite.Suite }

func TestEvents(t *testing.T) { suite.Run(t, new(eventsSuite)) }

func (s *eventsSuite) TestParseKubeAge() {
	for text, want := range map[string]time.Duration{
		"45s":    45 * time.Second,
		"5m":     5 * time.Minute,
		"5m10s":  5*time.Minute + 10*time.Second,
		"2h10m":  2*time.Hour + 10*time.Minute,
		"3h":     3 * time.Hour,
		"2d4h":   52 * time.Hour,
		"3d":     72 * time.Hour,
		"1y200d": 565 * 24 * time.Hour,
		"2y":     730 * 24 * time.Hour,
	} {
		got, ok := parseKubeAge(text)
		s.True(ok, text)
		s.Equal(want, got, text)
	}
	for _, text := range []string{"", "<unknown>", "-5m", "5x", "m5", "5", "5m3", "9999999999999y"} {
		_, ok := parseKubeAge(text)
		s.False(ok, text)
	}
}

func (s *eventsSuite) TestIsEventTable() {
	s.True(isEventTable(eventTable()))
	t := &metav1.Table{}
	for _, n := range []string{"count", "FIRST SEEN", "message", "Object", "reason", "TYPE", "last seen"} {
		t.ColumnDefinitions = append(t.ColumnDefinitions, metav1.TableColumnDefinition{Name: n})
	}
	s.True(isEventTable(t))
	t.ColumnDefinitions = t.ColumnDefinitions[1:]
	s.False(isEventTable(t))
	s.False(isEventTable(podTable()))
}

func (s *eventsSuite) TestCellCount() {
	for _, c := range []struct {
		cell any
		want int64
	}{
		{int64(4), 4}, {int(5), 5}, {int32(6), 6}, {float64(7), 7}, {"8", 8}, {" 9 ", 9},
		{nil, 1}, {int64(0), 1}, {int64(-3), 1}, {float64(2.5), 1}, {"many", 1}, {"0", 1}, {true, 1}, {float64(1e30), 1},
	} {
		s.Equal(c.want, cellCount(c.cell), "%#v", c.cell)
	}
}

func (s *eventsSuite) TestCollapseNonEventTableReturnsSamePointer() {
	t := podTable([3]string{"web-1", "prod", ""})
	got, err := CollapseEventTable(t)
	s.Require().NoError(err)
	s.Same(t, got)
}

func (s *eventsSuite) TestCollapseGroupsAndSums() {
	in := eventTable()
	in.Continue = "tok"
	before := in.DeepCopy()
	got, err := CollapseEventTable(in)
	s.Require().NoError(err)
	s.Equal(before, in, "input unchanged, priorities included")
	s.Require().Len(got.Rows, 3)
	s.Equal("tok", got.Continue)
	s.Equal(0, int(got.ColumnDefinitions[4].Priority))
	s.Equal(0, int(got.ColumnDefinitions[5].Priority))
	s.Equal(1, int(got.ColumnDefinitions[7].Priority))
	merged := got.Rows[0]
	s.Equal([]any{"2m", "Warning", "BackOff", "pod/web-1", "3h", int64(10), "Back-off restarting failed container", "web-1.b0"}, merged.Cells)
	s.Equal(in.Rows[0].Object, merged.Object, "first member's row object")
	s.Equal("Pulled", got.Rows[1].Cells[2])
	s.Equal("Scheduled", got.Rows[2].Cells[2])
	s.Equal(int64(1), got.Rows[1].Cells[5])
	s.Equal([]string{"Last Seen", "Type", "Reason", "Object", "First Seen", "Count", "Message", "Name"}, columnNames(got))
	tsv, err := TableToTSV(got, VerbosityStandard, false)
	s.Require().NoError(err)
	s.Equal([]string{"LAST SEEN", "TYPE", "REASON", "OBJECT", "FIRST SEEN", "COUNT", "MESSAGE"}, tsv.Columns)
	s.Equal("Back-off restarting failed container", tsv.Rows[0][6])
}

func columnNames(t *metav1.Table) []string {
	var names []string
	for _, c := range t.ColumnDefinitions {
		names = append(names, c.Name)
	}
	return names
}

func (s *eventsSuite) TestEventColumnOrder() {
	server := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{
		{Name: "Last Seen"}, {Name: "Type"}, {Name: "Reason"}, {Name: "Object"}, {Name: "Subobject"},
		{Name: "Source"}, {Name: "Message"}, {Name: "First Seen"}, {Name: "Count"}, {Name: "Name"},
	}}
	s.Equal([]int{0, 1, 2, 3, 4, 5, 7, 8, 6, 9}, eventColumnOrder(eventColumns(server), 10))

	local := &metav1.Table{ColumnDefinitions: eventColumnDefinitions()}
	s.Equal([]int{0, 1, 2, 3, 5, 6, 4, 7}, eventColumnOrder(eventColumns(local), 8))

	messageFirst := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{
		{Name: "Message"}, {Name: "Last Seen"}, {Name: "First Seen"}, {Name: "Count"},
	}}
	s.Equal([]int{2, 3, 0, 1}, eventColumnOrder(eventColumns(messageFirst), 4))
}

func (s *eventsSuite) TestPermuteColumns() {
	in := &metav1.Table{
		ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "a"}, {Name: "b", Priority: 1}, {Name: "c"}},
		Rows: []metav1.TableRow{
			rawRow("r1", "prod", "a1", "b1", "c1", "extra1"),
			rawRow("r2", "prod", "a2", "b2", "c2"),
		},
		ListMeta: metav1.ListMeta{Continue: "tok"},
	}
	before := in.DeepCopy()
	got, err := permuteColumns(in, []int{2, 0, 1})
	s.Require().NoError(err)
	s.Equal(before, in)
	s.Equal([]string{"c", "a", "b"}, columnNames(got))
	s.Equal(1, int(got.ColumnDefinitions[2].Priority))
	s.Equal([]any{"c1", "a1", "b1", "extra1"}, got.Rows[0].Cells)
	s.Equal([]any{"c2", "a2", "b2"}, got.Rows[1].Cells)
	s.Equal(in.Rows[0].Object, got.Rows[0].Object)
	s.Equal("tok", got.Continue)

	short, err := permuteColumns(&metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "a"}}, Rows: []metav1.TableRow{{Cells: []any{1, 2}}}}, []int{1, 0})
	s.Require().NoError(err)
	s.Equal([]string{"a"}, columnNames(short), "definitions shorter than order stay as they are")
	s.Equal([]any{2, 1}, short.Rows[0].Cells)
}

func (s *eventsSuite) TestPermuteColumnsErrors() {
	ok := &metav1.Table{Rows: []metav1.TableRow{{Cells: []any{1, 2}}, {Cells: []any{1}}}}
	_, err := permuteColumns(nil, []int{0})
	s.EqualError(err, "events: table is nil")
	_, err = permuteColumns(ok, []int{0, 0})
	s.EqualError(err, "events: column order [0 0] is not a permutation of 0..1")
	_, err = permuteColumns(ok, []int{0, 2})
	s.EqualError(err, "events: column order [0 2] is not a permutation of 0..1")
	_, err = permuteColumns(ok, []int{-1, 0})
	s.EqualError(err, "events: column order [-1 0] is not a permutation of 0..1")
	_, err = permuteColumns(ok, []int{1, 0})
	s.EqualError(err, "events: row 1 has 1 cells, order needs 2")
}

func (s *eventsSuite) TestCollapseAgesAndCounts() {
	t := &metav1.Table{ColumnDefinitions: eventColumnDefinitions(), Rows: []metav1.TableRow{
		eventRow("prod", "a", "<unknown>", "Warning", "R", "pod/a", "m", "<unknown>", "3"),
		eventRow("prod", "b", "5m", "Warning", "R", "pod/a", "m", "1h", float64(2)),
		eventRow("prod", "c", "2m", "Warning", "R", "pod/a", "m", "2h10m", nil),
		eventRow("prod", "d", "9m", "Warning", "R", "pod/a", "m", "<unknown>", int64(0)),
		eventRow("prod", "e", "<unknown>", "Warning", "R", "pod/b", "m", "", "x"),
	}}
	got, err := CollapseEventTable(t)
	s.Require().NoError(err)
	s.Require().Len(got.Rows, 2)
	s.Equal([]any{"2m", "Warning", "R", "pod/a", "2h10m", int64(7), "m", "a"}, got.Rows[0].Cells)
	s.Equal([]any{"<unknown>", "Warning", "R", "pod/b", "<unknown>", int64(1), "m", "e"}, got.Rows[1].Cells)
}

func (s *eventsSuite) TestCollapseKeyFields() {
	base := func(ns, name, typ, reason, object, message string) metav1.TableRow {
		return eventRow(ns, name, "1m", typ, reason, object, message, "2m", int64(1))
	}
	t := &metav1.Table{ColumnDefinitions: eventColumnDefinitions(), Rows: []metav1.TableRow{
		base("prod", "a", "Warning", "R", "pod/a", "m"),
		base("dev", "a", "Warning", "R", "pod/a", "m"),
		base("prod", "a", "Normal", "R", "pod/a", "m"),
		base("prod", "a", "Warning", "S", "pod/a", "m"),
		base("prod", "a", "Warning", "R", "pod/b", "m"),
		base("prod", "a", "Warning", "R", "pod/a", "n"),
		base("prod", "other-name", "Warning", "R", "pod/a", "m"),
		{Cells: base("", "nometa", "Warning", "R", "pod/a", "m").Cells},
	}}
	got, err := CollapseEventTable(t)
	s.Require().NoError(err)
	s.Require().Len(got.Rows, 7)
	s.Equal(int64(2), got.Rows[0].Cells[5], "rows differing only in name merge")
	for _, r := range got.Rows[1:] {
		s.Equal(int64(1), r.Cells[5])
	}
}

func (s *eventsSuite) TestCollapseErrors() {
	_, err := CollapseEventTable(nil)
	s.EqualError(err, "events: table is nil")
	t := eventTable()
	t.Rows[3].Cells = t.Rows[3].Cells[:4]
	_, err = CollapseEventTable(t)
	s.EqualError(err, "events: row 3 has 4 cells, table has 8 columns")
}

func (s *eventsSuite) TestCollapseEventsGroupsTypedEvents() {
	items := typedEvents()
	before := append([]corev1.Event(nil), items...)
	groups := collapseEvents(items)
	s.Equal(before, items, "input unchanged")
	s.Require().Len(groups, 3)
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	s.Equal("Scheduled", groups[0].Reason)
	s.Equal("Pulled", groups[1].Reason)
	g := groups[2]
	s.Equal(int64(10), g.Count)
	s.Equal(day.Add(9*time.Hour), g.FirstTimestamp)
	s.Equal(day.Add(11*time.Hour+58*time.Minute), g.LastTimestamp)
	s.Equal(g.LastTimestamp, g.sortTime)
	s.Equal("Back-off restarting failed container", g.Message)
}

func (s *eventsSuite) TestCollapseEventsCountsAndTimeFallbacks() {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	a := event("prod", "a", "Pod", "p", "", t0.Add(time.Hour))
	a.Count = 0
	a.FirstTimestamp = metav1.NewTime(t0.Add(30 * time.Minute))
	b := event("prod", "b", "Pod", "p", "", t0)
	b.Message = a.Message
	b.Count = 4
	b.LastTimestamp = metav1.Time{}
	b.EventTime = metav1.NewMicroTime(t0.Add(10 * time.Minute))
	groups := collapseEvents([]corev1.Event{a, b})
	s.Require().Len(groups, 1)
	s.Equal(int64(5), groups[0].Count)
	s.Equal(t0.Add(10*time.Minute), groups[0].FirstTimestamp, "EventTime when FirstTimestamp is unset, oldest wins")
	s.Equal(t0.Add(time.Hour), groups[0].LastTimestamp)

	created := event("prod", "c", "Pod", "p", "", time.Time{})
	created.LastTimestamp = metav1.Time{}
	created.CreationTimestamp = metav1.NewTime(t0)
	groups = collapseEvents([]corev1.Event{created})
	s.True(groups[0].FirstTimestamp.IsZero())
	s.True(groups[0].LastTimestamp.IsZero())
	s.Equal(t0, groups[0].sortTime)
	s.Equal(int64(3), groups[0].Count)
}

func (s *eventsSuite) TestCollapseEventsEmptyAndTies() {
	got := collapseEvents(nil)
	s.NotNil(got)
	s.Empty(got)

	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	x, y := event("prod", "x", "Pod", "p", "", t0), event("prod", "y", "Pod", "p", "", t0)
	groups := collapseEvents([]corev1.Event{y, x})
	s.Equal([]string{"msg y", "msg x"}, []string{groups[0].Message, groups[1].Message}, "ties keep first appearance")
	other := x
	other.Namespace = "dev"
	s.Len(collapseEvents([]corev1.Event{x, other}), 2, "namespace is part of the key")
}

func (s *eventsSuite) TestGroupEntry() {
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.FixedZone("x", 3600))
	s.Equal(map[string]any{
		"type": "Warning", "reason": "BackOff", "message": "m", "count": int64(2),
		"firstTimestamp": "2026-12-10T07:00:00Z", "lastTimestamp": "2026-12-10T08:00:00Z",
	}, groupEntry(eventGroup{Type: "Warning", Reason: "BackOff", Message: "m", Count: 2, FirstTimestamp: t0.Add(-time.Hour), LastTimestamp: t0}))
	s.Equal(map[string]any{"type": "", "reason": "", "message": "", "count": int64(1)}, groupEntry(eventGroup{Count: 1}))
}
