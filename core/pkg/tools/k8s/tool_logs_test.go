package k8s

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/yaml"
)

type logsSuite struct{ suite.Suite }

func TestLogsSuite(t *testing.T) { suite.Run(t, new(logsSuite)) }

func (s *logsSuite) logs(core *logsCore, in LogsInput) (string, []string, error) {
	c := newFakeCluster(newFakeDiscovery(nil))
	c.core = core
	res, _, err := (&server{cluster: c}).handleLogs(context.Background(), nil, in)
	if err != nil {
		return "", nil, err
	}
	var rest []string
	for i := 1; i < len(res.Content); i++ {
		rest = append(rest, resultText(s.T(), res, i))
	}
	return resultText(s.T(), res, 0), rest, nil
}

func (s *logsSuite) core(containers []string, body string, inits ...string) *logsCore {
	return newLogsCore(textSource(body), newPod("prod", "web-1", containers, inits...))
}

func (s *logsSuite) input() LogsInput {
	return LogsInput{Verbosity: "minimal", Namespace: "prod", Pod: "web-1"}
}

func (s *logsSuite) TestSingleContainerWithoutContainer() {
	out, extra, err := s.logs(s.core([]string{"app"}, "a\nb\n"), s.input())
	s.Require().NoError(err)
	s.Equal("a\nb\n", out)
	s.Empty(extra)
}

func (s *logsSuite) TestContainerSelection() {
	core := s.core([]string{"app", "sidecar"}, "x", "init")
	in := s.input()
	_, _, err := s.logs(core, in)
	s.ErrorIs(err, ErrInvalidArgument)
	s.Contains(err.Error(), "[app sidecar init]")

	in.Container = "nope"
	_, _, err = s.logs(core, in)
	s.ErrorIs(err, ErrInvalidArgument)
	s.Contains(err.Error(), "[app sidecar init]")

	in.Container = "init"
	_, _, err = s.logs(core, in)
	s.NoError(err)
}

func (s *logsSuite) TestInitContainerCountsTowardsAmbiguity() {
	_, _, err := s.logs(s.core([]string{"app"}, "x", "init"), s.input())
	s.ErrorIs(err, ErrInvalidArgument)
}

func (s *logsSuite) TestOptionsForwarded() {
	core := s.core([]string{"app"}, "x")
	in := s.input()
	in.Previous, in.TailLines, in.SinceSeconds, in.Timestamps = true, 5, 60, true
	_, _, err := s.logs(core, in)
	s.Require().NoError(err)
	s.Require().Len(core.calls, 1)
	opts := core.calls[0]
	s.Equal("app", opts.Container)
	s.True(opts.Previous)
	s.True(opts.Timestamps)
	s.Equal(int64(5), *opts.TailLines)
	s.Equal(int64(60), *opts.SinceSeconds)
	s.Equal(int64(MaxLogBytes+1), *opts.LimitBytes)

	_, _, err = s.logs(core, s.input())
	s.Require().NoError(err)
	s.Nil(core.calls[1].TailLines)
	s.Nil(core.calls[1].SinceSeconds)
}

func (s *logsSuite) TestInvalidInput() {
	core := s.core([]string{"app"}, "x")
	for name, mutate := range map[string]func(*LogsInput){
		"namespace": func(in *LogsInput) { in.Namespace = "" },
		"pod":       func(in *LogsInput) { in.Pod = "" },
		"tail":      func(in *LogsInput) { in.TailLines = -1 },
		"since":     func(in *LogsInput) { in.SinceSeconds = -1 },
	} {
		in := s.input()
		mutate(&in)
		_, _, err := s.logs(core, in)
		s.ErrorIs(err, ErrInvalidArgument, name)
	}
	in := s.input()
	in.Verbosity = "loud"
	_, _, err := s.logs(core, in)
	s.ErrorIs(err, ErrInvalidVerbosity)
}

func (s *logsSuite) TestExactLimitHasNoWarning() {
	body := strings.Repeat("a", MaxLogBytes-1) + "\n"
	out, extra, err := s.logs(s.core([]string{"app"}, body), s.input())
	s.Require().NoError(err)
	s.Len(out, MaxLogBytes)
	s.Empty(extra)
}

func (s *logsSuite) TestOverLimitCutsToLastLine() {
	body := "first\n" + strings.Repeat("a", MaxLogBytes) + "\n"
	out, extra, err := s.logs(s.core([]string{"app"}, body), s.input())
	s.Require().NoError(err)
	s.Equal("first\n", out)
	s.Equal([]string{"# warning: output truncated at 1048576 bytes; use tailLines or sinceSeconds"}, extra)
}

func (s *logsSuite) TestLongSingleLineHardCut() {
	out, extra, err := s.logs(s.core([]string{"app"}, strings.Repeat("a", MaxLogBytes+10)), s.input())
	s.Require().NoError(err)
	s.Len(out, MaxLogBytes)
	s.Len(extra, 1)
}

func (s *logsSuite) TestTruncateLog() {
	cut, truncated := truncateLog([]byte("ab\ncd\nef"), 4)
	s.Equal("ab\n", string(cut))
	s.True(truncated)
	cut, truncated = truncateLog([]byte("ab\ncd\nef"), 8)
	s.Equal("ab\ncd\nef", string(cut))
	s.False(truncated)
	cut, truncated = truncateLog([]byte("ab\ncd\n"), 5)
	s.Equal("ab\ncd", string(cut))
	s.True(truncated)
}

func (s *logsSuite) TestMetadataBlocks() {
	in := s.input()
	in.Verbosity = "standard"
	out, extra, err := s.logs(s.core([]string{"app"}, "line2\nline3\n"), in)
	s.Require().NoError(err)
	s.Equal("line2\nline3\n", out)
	s.Require().Len(extra, 1)
	var meta map[string]any
	s.Require().NoError(yaml.Unmarshal([]byte(extra[0]), &meta))
	s.Equal(map[string]any{"namespace": "prod", "pod": "web-1", "container": "app", "bytes": float64(12), "truncated": false}, meta)

	in.Verbosity, in.TailLines = "full", 2
	_, extra, err = s.logs(s.core([]string{"app"}, "x"), in)
	s.Require().NoError(err)
	s.NoError(yaml.Unmarshal([]byte(extra[0]), &meta))
	s.Equal(float64(2), meta["tailLines"])
	s.Contains(meta, "previous")
	s.Contains(meta, "sinceSeconds")
	s.Contains(meta, "timestamps")
}

func (s *logsSuite) TestMetadataPrecedesTruncationWarning() {
	in := s.input()
	in.Verbosity = "standard"
	_, extra, err := s.logs(s.core([]string{"app"}, strings.Repeat("a", MaxLogBytes+1)), in)
	s.Require().NoError(err)
	s.Require().Len(extra, 2)
	s.Contains(extra[0], "truncated: true")
	s.Contains(extra[1], "# warning: output truncated")
}

func (s *logsSuite) TestEmptyLog() {
	out, _, err := s.logs(s.core([]string{"app"}, ""), s.input())
	s.Require().NoError(err)
	s.Empty(out)
}

func (s *logsSuite) TestPodNotFound() {
	_, _, err := s.logs(newLogsCore(textSource("")), s.input())
	s.True(apierrors.IsNotFound(err))
}

func (s *logsSuite) TestStreamErrors() {
	boom := errors.New("boom")
	pod := newPod("prod", "web-1", []string{"app"})

	_, _, err := s.logs(newLogsCore(func(_ *corev1.PodLogOptions) (io.ReadCloser, error) { return nil, boom }, pod), s.input())
	s.ErrorIs(err, boom)

	mid := func(_ *corev1.PodLogOptions) (io.ReadCloser, error) {
		return io.NopCloser(&failingReader{data: "partial", err: boom}), nil
	}
	_, _, err = s.logs(newLogsCore(mid, pod), s.input())
	s.ErrorIs(err, boom)
	s.Contains(err.Error(), `reading logs of pod "web-1"`)
}

func (s *logsSuite) TestHardCutKeepsUTF8Boundary() {
	// "é" is two bytes; the limit falls between them.
	body := strings.Repeat("a", MaxLogBytes-1) + "é" + "tail"
	out, extra, err := s.logs(s.core([]string{"app"}, body), s.input())
	s.Require().NoError(err)
	s.Equal(strings.Repeat("a", MaxLogBytes-1), out)
	s.True(utf8.ValidString(out))
	s.Len(extra, 1)
}

func (s *logsSuite) TestRuneBoundary() {
	data := []byte("ab\xc3\xa9cd")
	s.Equal(2, runeBoundary(data, 3))
	s.Equal(4, runeBoundary(data, 4))
	s.Equal(0, runeBoundary([]byte("\xa9\xa9"), 1))
}
