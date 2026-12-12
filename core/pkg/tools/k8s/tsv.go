package k8s

import (
	"encoding/json"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// tsvEscaper escapes the characters that would break TSV structure.
var tsvEscaper = strings.NewReplacer("\\", `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

// TSV is a header plus rows, rendered as tab-separated text.
type TSV struct {
	Columns []string
	Rows    [][]string
}

// Render returns the TSV text: header line, then one line per row, each
// terminated by "\n". Cell escaping: backslash -> `\\`, tab -> `\t`,
// newline -> `\n`, carriage return -> `\r`. An empty Rows yields the header only.
//
// Raises:
//
//	error: Columns is empty
//	error: a row's length differs from len(Columns) (message names the row index)
func (t TSV) Render() (string, error) {
	if len(t.Columns) == 0 {
		return "", fmt.Errorf("tsv: no columns")
	}
	var b strings.Builder
	writeTSVLine(&b, t.Columns)
	for i, row := range t.Rows {
		if len(row) != len(t.Columns) {
			return "", fmt.Errorf("tsv: row %d has %d cells, want %d", i, len(row), len(t.Columns))
		}
		writeTSVLine(&b, row)
	}
	return b.String(), nil
}

// writeTSVLine writes one escaped, tab-joined, newline-terminated line.
func writeTSVLine(b *strings.Builder, cells []string) {
	for i, c := range cells {
		if i > 0 {
			b.WriteByte('\t')
		}
		b.WriteString(tsvEscaper.Replace(c))
	}
	b.WriteByte('\n')
}

// TableToTSV derives a TSV from an API server Table.
//
// Column rules:
//
//	minimal:  [NAMESPACE,] NAME            (from each row's PartialObjectMetadata)
//	standard: [NAMESPACE,] Table columns with Priority == 0
//	full:     [NAMESPACE,] all Table columns (any Priority)
//
// NAMESPACE is prepended only when includeNamespace is true. Column order
// follows the Table; column names are upper-cased like kubectl headers.
// Cells are rendered with fmt.Sprint; nil renders "".
//
// Raises:
//
//	error: table is nil
//	error: standard/full and the Table has no "Name" column
//	error: includeNamespace or minimal requires row metadata and a row Object
//	  does not decode to PartialObjectMetadata
func TableToTSV(table *metav1.Table, v Verbosity, includeNamespace bool) (TSV, error) {
	if table == nil {
		return TSV{}, fmt.Errorf("tsv: table is nil")
	}
	if v != VerbosityMinimal && !hasNameColumn(table) {
		return TSV{}, fmt.Errorf("tsv: table has no Name column")
	}
	needMeta := includeNamespace || v == VerbosityMinimal
	metas := make([]metav1.PartialObjectMetadata, len(table.Rows))
	if needMeta {
		for i, row := range table.Rows {
			meta, err := rowMetadata(row)
			if err != nil {
				return TSV{}, fmt.Errorf("tsv: row %d: %w", i, err)
			}
			metas[i] = meta
		}
	}

	var cols []string
	var keep []int
	if v != VerbosityMinimal {
		keep = tableColumnIndexes(table, v)
		for _, idx := range keep {
			cols = append(cols, strings.ToUpper(table.ColumnDefinitions[idx].Name))
		}
	} else {
		cols = []string{"NAME"}
	}
	if includeNamespace {
		cols = append([]string{"NAMESPACE"}, cols...)
	}

	rows := make([][]string, 0, len(table.Rows))
	for i, row := range table.Rows {
		var cells []string
		if includeNamespace {
			cells = append(cells, metas[i].Namespace)
		}
		if v == VerbosityMinimal {
			cells = append(cells, metas[i].Name)
		} else {
			cells = append(cells, rowCells(row, keep)...)
		}
		rows = append(rows, cells)
	}
	return TSV{Columns: cols, Rows: rows}, nil
}

// TableToSummary converts the one-row Table of a single object into an
// ordered summary.
//
// Every column is included regardless of Priority, in Table column order.
// Columns named "Name" (case-insensitive) are omitted: the object already
// carries its name. Each entry is a map with exactly one key (the column
// name, original casing) whose value is cellString of the row cell; the cell
// of a column named "Images" (case-insensitive) is passed through
// dedupeCommaList. Duplicate
// column names yield duplicate entries. When no column remains (a Table with
// only a Name column) the result is an empty, non-nil slice.
//
// Raises:
//
//	ErrSummaryUnavailable: table is nil
//	ErrSummaryUnavailable: table has zero rows
//	ErrSummaryUnavailable: table has more than one row (message states the count)
//	ErrSummaryUnavailable: the row has fewer cells than the Table has columns
func TableToSummary(table *metav1.Table) ([]any, error) {
	if table == nil {
		return nil, fmt.Errorf("%w: table is nil", ErrSummaryUnavailable)
	}
	switch n := len(table.Rows); {
	case n == 0:
		return nil, fmt.Errorf("%w: table has no rows", ErrSummaryUnavailable)
	case n > 1:
		return nil, fmt.Errorf("%w: table has %d rows, want 1", ErrSummaryUnavailable, n)
	}
	cells := table.Rows[0].Cells
	if len(cells) < len(table.ColumnDefinitions) {
		return nil, fmt.Errorf("%w: row has %d cells for %d columns", ErrSummaryUnavailable, len(cells), len(table.ColumnDefinitions))
	}
	out := []any{}
	for i, col := range table.ColumnDefinitions {
		if strings.EqualFold(col.Name, "Name") {
			continue
		}
		cell := cellString(cells[i])
		if strings.EqualFold(col.Name, "Images") {
			cell = dedupeCommaList(cell)
		}
		out = append(out, map[string]any{col.Name: cell})
	}
	return out, nil
}

// dedupeCommaList removes repeated elements from a comma-separated list,
// keeping the first occurrence of each element and the original order, and
// joins the result with "," (no added spaces). Elements are compared exactly.
// An empty string, a single element and a list without repeats are returned
// unchanged.
func dedupeCommaList(list string) string {
	parts := strings.Split(list, ",")
	if len(parts) < 2 {
		return list
	}
	seen := make(map[string]bool, len(parts))
	kept := parts[:0:0]
	for _, p := range parts {
		if seen[p] {
			continue
		}
		seen[p] = true
		kept = append(kept, p)
	}
	return strings.Join(kept, ",")
}

// hasNameColumn reports whether the Table defines a "Name" column.
func hasNameColumn(table *metav1.Table) bool {
	for _, c := range table.ColumnDefinitions {
		if strings.EqualFold(c.Name, "Name") {
			return true
		}
	}
	return false
}

// tableColumnIndexes returns the Table column indexes shown at verbosity v:
// Priority 0 only for standard, all for full.
func tableColumnIndexes(table *metav1.Table, v Verbosity) []int {
	var idx []int
	for i, c := range table.ColumnDefinitions {
		if v == VerbosityFull || c.Priority == 0 {
			idx = append(idx, i)
		}
	}
	return idx
}

// rowCells renders the cells at the given column indexes; cells missing from
// a short row are omitted so TSV.Render reports the raggedness.
func rowCells(row metav1.TableRow, keep []int) []string {
	cells := make([]string, 0, len(keep))
	for _, idx := range keep {
		if idx >= len(row.Cells) {
			continue
		}
		cells = append(cells, cellString(row.Cells[idx]))
	}
	return cells
}

// cellString renders a Table cell with fmt.Sprint; nil renders "".
func cellString(cell any) string {
	if cell == nil {
		return ""
	}
	return fmt.Sprint(cell)
}

// rowMetadata decodes a Table row's Object into PartialObjectMetadata.
func rowMetadata(row metav1.TableRow) (metav1.PartialObjectMetadata, error) {
	if meta, ok := row.Object.Object.(*metav1.PartialObjectMetadata); ok && meta != nil {
		return *meta, nil
	}
	if len(row.Object.Raw) == 0 {
		return metav1.PartialObjectMetadata{}, fmt.Errorf("row has no object metadata")
	}
	var meta metav1.PartialObjectMetadata
	if err := json.Unmarshal(row.Object.Raw, &meta); err != nil {
		return metav1.PartialObjectMetadata{}, fmt.Errorf("decoding row metadata: %w", err)
	}
	return meta, nil
}
