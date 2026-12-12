package k8s

import (
	"testing"

	"github.com/stretchr/testify/suite"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

type tsvSuite struct{ suite.Suite }

func TestTSVSuite(t *testing.T) { suite.Run(t, new(tsvSuite)) }

func (s *tsvSuite) TestRenderHeaderOnly() {
	out, err := TSV{Columns: []string{"A", "B"}}.Render()
	s.Require().NoError(err)
	s.Equal("A\tB\n", out)
}

func (s *tsvSuite) TestRenderEscapes() {
	out, err := TSV{Columns: []string{"A"}, Rows: [][]string{{"a\tb\nc\rd\\e"}}}.Render()
	s.Require().NoError(err)
	s.Equal("A\na\\tb\\nc\\rd\\\\e\n", out)
}

func (s *tsvSuite) TestRenderErrors() {
	_, err := TSV{}.Render()
	s.Error(err)

	_, err = TSV{Columns: []string{"A", "B"}, Rows: [][]string{{"1", "2"}, {"3"}}}.Render()
	s.Require().Error(err)
	s.Contains(err.Error(), "row 1")
}

func rawRow(name, ns string, cells ...any) metav1.TableRow {
	raw := `{"metadata":{"name":"` + name + `"`
	if ns != "" {
		raw += `,"namespace":"` + ns + `"`
	}
	raw += `}}`
	return metav1.TableRow{Cells: cells, Object: runtime.RawExtension{Raw: []byte(raw)}}
}

func tableFixture() *metav1.Table {
	return &metav1.Table{
		ColumnDefinitions: []metav1.TableColumnDefinition{
			{Name: "Name"}, {Name: "Status"}, {Name: "IP", Priority: 1},
		},
		Rows: []metav1.TableRow{
			rawRow("web-1", "prod", "web-1", "Running", "10.0.0.1"),
			rawRow("web-2", "dev", "web-2", nil, "10.0.0.2"),
		},
	}
}

func (s *tsvSuite) TestTableToTSVMinimal() {
	t, err := TableToTSV(tableFixture(), VerbosityMinimal, false)
	s.Require().NoError(err)
	s.Equal([]string{"NAME"}, t.Columns)
	s.Equal([][]string{{"web-1"}, {"web-2"}}, t.Rows)
}

func (s *tsvSuite) TestTableToTSVNamespaceFirst() {
	t, err := TableToTSV(tableFixture(), VerbosityMinimal, true)
	s.Require().NoError(err)
	s.Equal([]string{"NAMESPACE", "NAME"}, t.Columns)
	s.Equal([][]string{{"prod", "web-1"}, {"dev", "web-2"}}, t.Rows)
}

func (s *tsvSuite) TestTableToTSVStandardExcludesPriority() {
	t, err := TableToTSV(tableFixture(), VerbosityStandard, false)
	s.Require().NoError(err)
	s.Equal([]string{"NAME", "STATUS"}, t.Columns)
	s.Equal([]string{"web-2", ""}, t.Rows[1], "nil cell renders empty")
}

func (s *tsvSuite) TestTableToTSVFullIncludesAll() {
	t, err := TableToTSV(tableFixture(), VerbosityFull, true)
	s.Require().NoError(err)
	s.Equal([]string{"NAMESPACE", "NAME", "STATUS", "IP"}, t.Columns)
	s.Equal([]string{"prod", "web-1", "Running", "10.0.0.1"}, t.Rows[0])
}

func (s *tsvSuite) TestTableToTSVStandardNeedsNoMetadata() {
	tbl := tableFixture()
	tbl.Rows[0].Object = runtime.RawExtension{}
	_, err := TableToTSV(tbl, VerbosityStandard, false)
	s.NoError(err)
}

func (s *tsvSuite) TestTableToTSVTypedMetadata() {
	tbl := &metav1.Table{Rows: []metav1.TableRow{{
		Object: runtime.RawExtension{Object: &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: "n", Namespace: "ns"}}},
	}}}
	t, err := TableToTSV(tbl, VerbosityMinimal, true)
	s.Require().NoError(err)
	s.Equal([][]string{{"ns", "n"}}, t.Rows)
}

func (s *tsvSuite) TestTableToTSVUndecodableMetadata() {
	tbl := tableFixture()
	tbl.Rows[1].Object = runtime.RawExtension{Raw: []byte(`{"metadata": 5}`)}
	_, err := TableToTSV(tbl, VerbosityMinimal, false)
	s.Require().Error(err)
	s.Contains(err.Error(), "row 1")

	tbl.Rows[1].Object = runtime.RawExtension{}
	_, err = TableToTSV(tbl, VerbosityMinimal, false)
	s.Error(err)
}

func (s *tsvSuite) TestTableToTSVNilTable() {
	_, err := TableToTSV(nil, VerbosityMinimal, false)
	s.Error(err)
}

func (s *tsvSuite) TestTableToTSVZeroRows() {
	tbl := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name"}}}
	t, err := TableToTSV(tbl, VerbosityStandard, false)
	s.Require().NoError(err)
	out, err := t.Render()
	s.Require().NoError(err)
	s.Equal("NAME\n", out)
}

func (s *tsvSuite) TestTableToTSVShortRowFailsRender() {
	tbl := tableFixture()
	tbl.Rows[0].Cells = []any{"web-1"}
	t, err := TableToTSV(tbl, VerbosityStandard, false)
	s.Require().NoError(err)
	_, err = t.Render()
	s.Error(err)
}

func (s *tsvSuite) TestTableToTSVNoNameColumn() {
	tbl := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Status"}}}
	for _, v := range []Verbosity{VerbosityStandard, VerbosityFull} {
		_, err := TableToTSV(tbl, v, false)
		s.Error(err)
	}
	_, err := TableToTSV(tbl, VerbosityMinimal, false)
	s.NoError(err)
}

func (s *tsvSuite) TestTableToSummaryKeepsOrderAndAllPriorities() {
	table := &metav1.Table{
		ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name"}, {Name: "Status"}, {Name: "IP", Priority: 1}, {Name: "name"}, {Name: "Status"}},
		Rows:              []metav1.TableRow{rawRow("web-1", "", "web-1", "Running", nil, "web-1", int64(3))},
	}
	got, err := TableToSummary(table)
	s.Require().NoError(err)
	s.Equal([]any{
		map[string]any{"Status": "Running"},
		map[string]any{"IP": ""},
		map[string]any{"Status": "3"},
	}, got)
}

func (s *tsvSuite) TestTableToSummaryNameOnlyIsEmptyNonNil() {
	table := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name"}}, Rows: []metav1.TableRow{rawRow("a", "", "a")}}
	got, err := TableToSummary(table)
	s.Require().NoError(err)
	s.NotNil(got)
	s.Empty(got)
}

func (s *tsvSuite) TestTableToSummaryUnusableTables() {
	cols := []metav1.TableColumnDefinition{{Name: "Name"}, {Name: "Age"}}
	cases := map[string]*metav1.Table{
		"nil":      nil,
		"no rows":  {ColumnDefinitions: cols},
		"two rows": {ColumnDefinitions: cols, Rows: []metav1.TableRow{rawRow("a", "", "a", "1d"), rawRow("b", "", "b", "1d")}},
		"short":    {ColumnDefinitions: cols, Rows: []metav1.TableRow{rawRow("a", "", "a")}},
	}
	for name, table := range cases {
		_, err := TableToSummary(table)
		s.ErrorIs(err, ErrSummaryUnavailable, name)
	}
	_, err := TableToSummary(cases["two rows"])
	s.Contains(err.Error(), "2 rows")
}

func (s *tsvSuite) TestTableToSummaryDedupesImagesColumnOnly() {
	table := &metav1.Table{
		ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name"}, {Name: "Containers"}, {Name: "Images"}, {Name: "images"}, {Name: "Selector"}},
		Rows:              []metav1.TableRow{rawRow("web", "", "web", "app,app", "a:1,b:2,a:1", "x,x", "k=v,k=v")},
	}
	got, err := TableToSummary(table)
	s.Require().NoError(err)
	s.Equal([]any{
		map[string]any{"Containers": "app,app"},
		map[string]any{"Images": "a:1,b:2"},
		map[string]any{"images": "x"},
		map[string]any{"Selector": "k=v,k=v"},
	}, got)
}

func (s *tsvSuite) TestDedupeCommaList() {
	cases := map[string]string{
		"a,b,a":                             "a,b",
		"a,a,a":                             "a",
		"a,b,c":                             "a,b,c",
		"":                                  "",
		"a":                                 "a",
		"c,b,c,a,b":                         "c,b,a",
		"A,a":                               "A,a",
		"reg.io/x/y:1.0,z:2,reg.io/x/y:1.0": "reg.io/x/y:1.0,z:2",
	}
	for in, want := range cases {
		s.Equal(want, dedupeCommaList(in), in)
	}
}
