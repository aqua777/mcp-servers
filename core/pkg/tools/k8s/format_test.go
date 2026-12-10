package k8s

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type formatTestSuite struct {
	suite.Suite
	ci ContextInfo
}

func TestFormatTestSuite(t *testing.T) {
	suite.Run(t, new(formatTestSuite))
}

func (s *formatTestSuite) SetupTest() {
	s.ci = ContextInfo{Name: "prod", Cluster: "prod-cl", Server: "https://api.prod"}
}

func newTestFormatter(opts Options) *formatter {
	norm, err := normalizeOptions(opts)
	if err != nil {
		panic(err)
	}
	return newFormatter(norm)
}

func resultText(res *mcp.CallToolResult) string {
	return res.Content[0].(*mcp.TextContent).Text
}

func (s *formatTestSuite) TestResolveFormatPrecedence() {
	f := newTestFormatter(Options{})
	got, err := f.resolveFormat("")
	s.Require().NoError(err)
	s.Equal("text", got)
	got, err = f.resolveFormat("json")
	s.Require().NoError(err)
	s.Equal("json", got)

	got, err = newTestFormatter(Options{AIMode: true}).resolveFormat("")
	s.Require().NoError(err)
	s.Equal("text", got) // AIMode keeps the compact text default
	got, err = newTestFormatter(Options{AIMode: true}).resolveFormat("text")
	s.Require().NoError(err)
	s.Equal("text", got)

	got, err = newTestFormatter(Options{OutputFormat: "json"}).resolveFormat("")
	s.Require().NoError(err)
	s.Equal("json", got)

	_, err = f.resolveFormat("yaml")
	s.Error(err)
}

func (s *formatTestSuite) TestHeader() {
	f := newTestFormatter(Options{})
	s.Equal("context: prod  cluster: prod-cl  namespace: payments", f.header(s.ci, "payments"))
	s.Equal("context: prod  cluster: prod-cl", f.header(s.ci, ""))
}

func (s *formatTestSuite) TestOkText() {
	f := newTestFormatter(Options{})
	res, err := f.ok("text", s.ci, "ns", "line1\nline2", nil)
	s.Require().NoError(err)
	s.False(res.IsError)
	s.Equal("context: prod  cluster: prod-cl  namespace: ns\nline1\nline2", resultText(res))
}

func (s *formatTestSuite) TestOkJSON() {
	f := newTestFormatter(Options{})
	res, err := f.ok("json", s.ci, "ns", "ignored", map[string]int{"n": 1})
	s.Require().NoError(err)
	var got map[string]any
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	s.Equal("prod", got["context"])
	s.Equal("prod-cl", got["cluster"])
	s.Equal("ns", got["namespace"])
	s.Equal(map[string]any{"n": float64(1)}, got["data"])
}

func (s *formatTestSuite) TestOkJSONMarshalFailure() {
	_, err := newTestFormatter(Options{}).ok("json", s.ci, "", "", func() {})
	s.Error(err)
}

func (s *formatTestSuite) TestOkTruncatesAtRecordBoundary() {
	f := newTestFormatter(Options{MaxOutputBytes: 20})
	res, err := f.ok("text", s.ci, "", "aaaaaaaa\nbbbbbbbb\ncccccccc\ndddddddd", nil)
	s.Require().NoError(err)
	txt := resultText(res)
	s.Contains(txt, "aaaaaaaa\nbbbbbbbb\n[truncated: 2 records, 18 bytes omitted]")
	s.NotContains(txt, "cccccccc")
}

func (s *formatTestSuite) TestOkDoesNotTruncateUnderCap() {
	res, err := newTestFormatter(Options{}).ok("text", s.ci, "", "a\nb", nil)
	s.Require().NoError(err)
	s.NotContains(resultText(res), "truncated")
}

func (s *formatTestSuite) TestTruncateRecords() {
	text, recs, bytes := truncateRecords([]string{"ab", "cd"}, 5)
	s.Equal("ab\ncd", text)
	s.Zero(recs)
	s.Zero(bytes)

	text, recs, bytes = truncateRecords([]string{"abcdef", "gh"}, 3)
	s.Equal("[truncated: 2 records, 9 bytes omitted]", text)
	s.Equal(2, recs)
	s.Equal(9, bytes)
}

func (s *formatTestSuite) TestFailForbiddenTextAndJSON() {
	apiErr := &APIError{Reason: "Forbidden", Message: "denied", Verb: "list", Resource: "pods", Namespace: "kube-system", Context: "prod"}

	res := newTestFormatter(Options{}).fail(s.ci, apiErr)
	s.True(res.IsError)
	txt := resultText(res)
	s.True(strings.HasPrefix(txt, "error: "))
	for _, want := range []string{"Forbidden", "verb=list", "resource=pods", "namespace=kube-system"} {
		s.Contains(txt, want)
	}

	res = newTestFormatter(Options{OutputFormat: "json"}).fail(s.ci, apiErr)
	body := s.decodeError(res)
	s.Equal("list", body["verb"])
	s.Equal("pods", body["resource"])
	s.Equal("kube-system", body["namespace"])
}

func (s *formatTestSuite) decodeError(res *mcp.CallToolResult) map[string]any {
	var got map[string]map[string]any
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	return got["error"]
}

func (s *formatTestSuite) TestFailTransportNamesContextAndServer() {
	err := &APIError{Reason: "Unreachable", Message: "dial tcp refused", Server: "https://api.prod"}
	res := newTestFormatter(Options{}).fail(s.ci, err)
	s.Contains(resultText(res), "context=prod")
	s.Contains(resultText(res), "server=https://api.prod")
}

func (s *formatTestSuite) TestFailAIModeDocumentedKeys() {
	res := newTestFormatter(Options{AIMode: true}).fail(s.ci, fmt.Errorf("wrapped: %w", errors.New("plain")))
	s.True(res.IsError)
	body := s.decodeError(res)
	for _, k := range []string{"reason", "message", "context"} {
		s.Contains(body, k)
	}
	for _, k := range []string{"verb", "resource", "namespace", "server"} {
		s.NotContains(body, k, "empty fields are omitted")
	}
	s.Equal("prod", body["context"])
	full := s.decodeError(newTestFormatter(Options{AIMode: true}).fail(s.ci,
		&APIError{Reason: "Forbidden", Message: "no", Verb: "list", Resource: "pods", Namespace: "x", Server: "https://s"}))
	for _, k := range []string{"verb", "resource", "namespace", "server"} {
		s.Contains(full, k)
	}
	s.Contains(body["message"], "plain")
}

func (s *formatTestSuite) TestFailPlainErrorText() {
	res := newTestFormatter(Options{}).fail(s.ci, errors.New("boom"))
	s.Equal("error: boom", resultText(res))
}

func (s *formatTestSuite) TestFailWrappedAPIErrorKeepsStructure() {
	err := fmt.Errorf("outer: %w", &APIError{Reason: "NotFound", Message: "gone"})
	body := s.decodeError(newTestFormatter(Options{AIMode: true}).fail(s.ci, err))
	s.Equal("NotFound", body["reason"])
	s.Equal("prod", body["context"])
}

func (s *formatTestSuite) TestAPIErrorWithoutReasonOrAttrs() {
	s.Equal("Error: oops", (&APIError{Message: "oops"}).Error())
}

func (s *formatTestSuite) TestRenderTable() {
	t := &Table{
		Columns: []TableColumn{{Name: "Name"}, {Name: "Status"}},
		Rows:    []TableRow{{Cells: []any{"a", "Running"}}, {Cells: []any{"long-name", 3}}},
	}
	s.Equal("NAME\tSTATUS\na\tRunning\nlong-name\t3", renderTable(t, false))
	t.Continue = "tok"
	s.Equal("continue: tok\nNAME\tSTATUS\na\tRunning\nlong-name\t3", renderTable(t, false))
	n := int64(2)
	t.RemainingItem = &n
	s.True(strings.HasPrefix(renderTable(t, false), "continue: tok  remaining: 2\n"))
}

func (s *formatTestSuite) TestInvalidArgument() {
	s.NoError(invalidArgument(nil))

	var apiErr *APIError
	s.Require().ErrorAs(invalidArgument(errors.New("bad input")), &apiErr)
	s.Equal(reasonInvalidArgument, apiErr.Reason)
	s.Equal("bad input", apiErr.Message)

	existing := &APIError{Reason: "NotFound", Message: "gone"}
	s.Same(existing, invalidArgument(existing))
	wrapped := fmt.Errorf("outer: %w", existing)
	s.Equal(wrapped, invalidArgument(wrapped))
}

func (s *formatTestSuite) TestFailInvalidArgument() {
	err := invalidArgument(errors.New("bad input"))
	s.Equal("error: InvalidArgument: bad input", resultText(newTestFormatter(Options{}).fail(s.ci, err)))

	body := s.decodeError(newTestFormatter(Options{AIMode: true}).fail(s.ci, err))
	s.Equal("InvalidArgument", body["reason"])
	s.Equal("bad input", body["message"])
	s.Equal("prod", body["context"])
}

func (s *formatTestSuite) TestResolveFormatInvalidIsInvalidArgument() {
	_, err := newTestFormatter(Options{}).resolveFormat("yaml")
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal(reasonInvalidArgument, apiErr.Reason)
}
