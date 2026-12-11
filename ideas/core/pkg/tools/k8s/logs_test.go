package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"
)

type logsTestSuite struct {
	suite.Suite
}

func TestLogsTestSuite(t *testing.T) {
	suite.Run(t, new(logsTestSuite))
}

const (
	logPodPath = "/api/v1/namespaces/default/pods/web-1"
	logPath    = logPodPath + "/log"
)

// podWithContainers builds a pod object with the given container names.
func podWithContainers(t *testing.T, containers, initContainers, ephemeral []string) stubResponse {
	named := func(names []string) []any {
		out := make([]any, len(names))
		for i, n := range names {
			out[i] = map[string]any{"name": n}
		}
		return out
	}
	return stubResponse{Body: jsonBody(t, map[string]any{
		"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "web-1", "namespace": "default"},
		"spec": map[string]any{
			"containers": named(containers), "initContainers": named(initContainers), "ephemeralContainers": named(ephemeral),
		},
	})}
}

func (s *logsTestSuite) serve(opts Options, pod stubResponse, logs stubResponse) (callFn func(map[string]any) (string, bool), api *fakeAPI) {
	cs, api := serveTools(s.T(), opts, map[string]stubResponse{logPodPath: pod, logPath: logs})
	return func(args map[string]any) (string, bool) {
		res := callTool(s.T(), cs, ToolGetLogs, args)
		return resultText(res), res.IsError
	}, api
}

func (s *logsTestSuite) TestSingleContainerAndDefaultTail() {
	for _, args := range []map[string]any{{"pod": "web-1"}, {"pod": "web-1", "tail_lines": 0}} {
		call, api := s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil), stubResponse{Body: "hello\n"})
		text, isErr := call(args)
		s.False(isErr, text)
		s.Contains(text, "hello")
		q := api.queryOf(s.T(), logPath)
		s.Equal("200", q.Get("tailLines"), args)
		s.Equal("app", q.Get("container"))
		s.Empty(q.Get("previous"))
		s.Empty(q.Get("follow"))
	}
}

func (s *logsTestSuite) TestConfiguredDefaultAndExplicitTail() {
	call, api := s.serve(Options{DefaultTailLines: 7}, podWithContainers(s.T(), []string{"app"}, nil, nil), stubResponse{Body: "x\n"})
	_, _ = call(map[string]any{"pod": "web-1"})
	s.Equal("7", api.queryOf(s.T(), logPath).Get("tailLines"))
	_, _ = call(map[string]any{"pod": "web-1", "tail_lines": 5})
	s.Equal("5", api.queryOf(s.T(), logPath).Get("tailLines"))
}

func (s *logsTestSuite) TestNegativeTailRejected() {
	call, api := s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil), stubResponse{})
	text, isErr := call(map[string]any{"pod": "web-1", "tail_lines": -1})
	s.True(isErr)
	s.Contains(text, "tail_lines")
	s.Empty(api.requests())
}

func (s *logsTestSuite) TestMultiContainerNeedsContainerName() {
	call, _ := s.serve(Options{}, podWithContainers(s.T(), []string{"app", "sidecar"}, []string{"init-db"}, []string{"debugger"}), stubResponse{Body: "x\n"})
	text, isErr := call(map[string]any{"pod": "web-1"})
	s.True(isErr)
	for _, name := range []string{"app", "sidecar", "init-db", "debugger"} {
		s.Contains(text, name)
	}
	text, isErr = call(map[string]any{"pod": "web-1", "container": "nope"})
	s.True(isErr)
	s.Contains(text, `"nope"`)
	s.Contains(text, "valid containers: init-db, app, sidecar, debugger")
	text, isErr = call(map[string]any{"pod": "web-1", "container": "sidecar"})
	s.False(isErr, text)
}

func (s *logsTestSuite) TestPreviousAndMissingPrevious() {
	call, api := s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil), stubResponse{Body: "crash\n"})
	text, isErr := call(map[string]any{"pod": "web-1", "previous": true})
	s.False(isErr, text)
	s.Equal("true", api.queryOf(s.T(), logPath).Get("previous"))

	call, _ = s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil),
		stubResponse{Status: 400, Body: statusBody(400, "BadRequest", "previous terminated container \"app\" in pod \"web-1\" not found")})
	text, isErr = call(map[string]any{"pod": "web-1", "previous": true})
	s.True(isErr)
	s.Contains(text, "previous terminated container")
}

func (s *logsTestSuite) TestSince() {
	call, api := s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil), stubResponse{Body: "x\n"})
	_, _ = call(map[string]any{"pod": "web-1", "since": "90s"})
	q := api.queryOf(s.T(), logPath)
	s.Equal("90", q.Get("sinceSeconds"))
	s.Empty(q.Get("sinceTime"))
	_, _ = call(map[string]any{"pod": "web-1", "since": "2026-01-02T03:04:05Z"})
	q = api.queryOf(s.T(), logPath)
	s.Equal("2026-01-02T03:04:05Z", q.Get("sinceTime"))
	s.Empty(q.Get("sinceSeconds"))
	text, isErr := call(map[string]any{"pod": "web-1", "since": "yesterday"})
	s.True(isErr)
	s.Contains(text, "since")
}

func (s *logsTestSuite) TestOutputOverCapKeepsNewestLines() {
	call, _ := s.serve(Options{MaxLogBytes: 20}, podWithContainers(s.T(), []string{"app"}, nil, nil),
		stubResponse{Body: "line1\nline2\nline3\nline4\n"})
	text, isErr := call(map[string]any{"pod": "web-1"})
	s.False(isErr, text)
	s.Contains(text, "[truncated: 6 bytes of older log output omitted]")
	s.Contains(text, "line2\nline3\nline4")
	s.NotContains(text, "line1")
}

func (s *logsTestSuite) TestLogCapIsIndependentOfOutputCap() {
	call, _ := s.serve(Options{MaxOutputBytes: 8}, podWithContainers(s.T(), []string{"app"}, nil, nil),
		stubResponse{Body: "0123456789\nabcdefghij\n"})
	text, _ := call(map[string]any{"pod": "web-1"})
	s.Contains(text, "abcdefghij")
	s.NotContains(text, "truncated")
}

func (s *logsTestSuite) TestFollowIsNotAnArgument() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		logPodPath: podWithContainers(s.T(), []string{"app"}, nil, nil), logPath: {Body: "x\n"},
	})
	tools, err := cs.ListTools(context.Background(), nil)
	s.Require().NoError(err)
	for _, tl := range tools.Tools {
		if tl.Name != ToolGetLogs {
			continue
		}
		props := tl.InputSchema.(map[string]any)["properties"].(map[string]any)
		s.NotContains(props, "follow")
	}
	res := callTool(s.T(), cs, ToolGetLogs, map[string]any{"pod": "web-1", "follow": true})
	s.False(res.IsError)
	s.Empty(api.queryOf(s.T(), logPath).Get("follow"))
}

func (s *logsTestSuite) TestErrorsAndScope() {
	cs, api := serveTools(s.T(), Options{AllowedNamespaces: []string{"a"}}, map[string]stubResponse{
		"/api/v1/namespaces/a/pods/gone": {Status: 404, Body: statusBody(404, "NotFound", `pods "gone" not found`)},
	})
	res := callTool(s.T(), cs, ToolGetLogs, map[string]any{"pod": "web-1", "namespace": "b"})
	s.True(res.IsError)
	s.Contains(resultText(res), "not allowed")
	s.Empty(api.requests())
	res = callTool(s.T(), cs, ToolGetLogs, map[string]any{"pod": "gone", "namespace": "a"})
	s.True(res.IsError)
	s.Contains(resultText(res), "NotFound")
	res = callTool(s.T(), cs, ToolGetLogs, map[string]any{"pod": "Bad_Pod"})
	s.True(res.IsError)
}

func (s *logsTestSuite) TestLogStreamFailure() {
	call, _ := s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil),
		stubResponse{Status: 500, Body: statusBody(500, "InternalError", "kubelet unreachable")})
	text, isErr := call(map[string]any{"pod": "web-1"})
	s.True(isErr)
	s.Contains(text, "kubelet unreachable")
}

func (s *logsTestSuite) TestJSONFormat() {
	call, _ := s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil), stubResponse{Body: "hi\n"})
	text, isErr := call(map[string]any{"pod": "web-1", "format": "json"})
	s.False(isErr)
	var env struct {
		Data LogResult `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(text), &env))
	s.Equal(LogResult{Container: "app", Text: "hi\n"}, env.Data)
}

func (s *logsTestSuite) TestTruncateLogTail() {
	cases := []struct {
		name, text string
		limit      int
		kept       string
		omitted    int
	}{
		{"fits", "a\nb\n", 10, "a\nb\n", 0},
		{"exact boundary", "aa\nbb\ncc\n", 6, "bb\ncc\n", 3},
		{"aligned forward", "aaa\nbbb\nccc\n", 6, "ccc\n", 8},
		{"single long line keeps raw tail", "abcdefghij", 4, "ghij", 6},
		{"newest line over limit keeps raw tail", "a\nbcdefgh\n", 4, "fgh\n", 6},
	}
	for _, tc := range cases {
		kept, omitted := truncateLogTail(tc.text, tc.limit)
		s.Equal(tc.kept, kept, tc.name)
		s.Equal(tc.omitted, omitted, tc.name)
	}
}

func (s *logsTestSuite) TestLogStreamErrorIsReported() {
	call, _ := s.serve(Options{}, podWithContainers(s.T(), []string{"app"}, nil, nil),
		stubResponse{Status: 403, Body: statusBody(403, "Forbidden", "no logs")})
	text, isErr := call(map[string]any{"pod": "web-1"})
	s.True(isErr)
	s.Contains(text, "Forbidden")
}

func (s *logsTestSuite) TestLogBodyReadFailure() {
	pod := podWithContainers(s.T(), []string{"app"}, nil, nil).Body
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == logPath {
			// Declare more bytes than are sent so the body read fails mid-stream.
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("partial"))
			return
		}
		_, _ = w.Write([]byte(pod))
	}))
	s.T().Cleanup(srv.Close)
	c := mustCluster(s.T(), Options{Kubeconfig: writeKubeconfig(s.T(), testKubeconfig(srv.URL, "a", "a"))})
	_, err := c.Logs(context.Background(), LogRequest{Pod: "web-1"})
	s.Require().Error(err)
}
