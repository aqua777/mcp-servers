package k8s

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type validationTestSuite struct {
	suite.Suite
}

func TestValidationTestSuite(t *testing.T) {
	suite.Run(t, new(validationTestSuite))
}

func (s *validationTestSuite) TestZeroValueGetsDefaults() {
	got, err := normalizeOptions(Options{})
	s.Require().NoError(err)
	s.Equal(30*time.Second, got.RequestTimeout)
	s.Equal(int64(200), got.DefaultTailLines)
	s.Equal(262144, got.MaxLogBytes)
	s.Equal(262144, got.MaxOutputBytes)
	s.Equal("text", got.OutputFormat)
}

func (s *validationTestSuite) TestExplicitValuesKept() {
	in := Options{OutputFormat: "json", RequestTimeout: time.Second, DefaultTailLines: 5, MaxLogBytes: 6, MaxOutputBytes: 7}
	got, err := normalizeOptions(in)
	s.Require().NoError(err)
	s.Equal(in, got)
}

func (s *validationTestSuite) TestAIModeKeepsCompactText() {
	got, err := normalizeOptions(Options{AIMode: true})
	s.Require().NoError(err)
	s.Equal("text", got.OutputFormat)
}

func (s *validationTestSuite) TestInvalidOptionsRejected() {
	cases := map[string]Options{
		"format":          {OutputFormat: "yaml"},
		"timeout":         {RequestTimeout: -time.Second},
		"tail":            {DefaultTailLines: -1},
		"log bytes":       {MaxLogBytes: -1},
		"output bytes":    {MaxOutputBytes: -1},
		"dup context":     {AllowedContexts: []string{"a", "a"}},
		"empty context":   {AllowedContexts: []string{""}},
		"dup namespace":   {AllowedNamespaces: []string{"a", "a"}},
		"empty namespace": {AllowedNamespaces: []string{"a", ""}},
	}
	for name, opts := range cases {
		_, err := normalizeOptions(opts)
		s.Error(err, name)
	}
}

func (s *validationTestSuite) TestAllowlistErrorsNameField() {
	_, err := normalizeOptions(Options{AllowedContexts: []string{"x", "x"}})
	s.ErrorContains(err, "AllowedContexts")
	s.ErrorContains(err, `"x"`)
}

type scopeTestSuite struct {
	suite.Suite
}

func TestScopeTestSuite(t *testing.T) {
	suite.Run(t, new(scopeTestSuite))
}

func (s *scopeTestSuite) TestCheckNamespaceScope() {
	allowed := []string{"a", "c"}
	cases := []struct {
		name                     string
		allowed                  []string
		ns                       string
		all, clusterScoped, isNS bool
		wantErr                  string
	}{
		{name: "empty allowlist permits anything", ns: "zzz", all: true, clusterScoped: true},
		{name: "allowed namespace", allowed: allowed, ns: "a"},
		{name: "other namespace", allowed: allowed, ns: "b", wantErr: `namespace "b" is not allowed`},
		{name: "all namespaces", allowed: allowed, all: true, wantErr: "all_namespaces"},
		{name: "cluster scoped", allowed: allowed, clusterScoped: true, wantErr: "cluster-scoped"},
		{name: "namespaces kind", allowed: allowed, clusterScoped: true, isNS: true},
	}
	for _, tc := range cases {
		err := checkNamespaceScope(tc.allowed, tc.ns, tc.all, tc.clusterScoped, tc.isNS)
		if tc.wantErr == "" {
			s.NoError(err, tc.name)
			continue
		}
		s.Require().ErrorIs(err, ErrScope, tc.name)
		s.Contains(err.Error(), tc.wantErr, tc.name)
		s.Contains(err.Error(), "a, c", tc.name)
	}
}

func (s *scopeTestSuite) TestValidateName() {
	s.NoError(validateName("name", "web-1.example"))
	for _, bad := range []string{"Pod_1", "../x", "a/b", ""} {
		err := validateName("namespace", bad)
		s.Require().Error(err, bad)
		s.Contains(err.Error(), `"namespace"`, bad)
	}
}

func (s *scopeTestSuite) TestValidateSelector() {
	s.NoError(validateSelector(selectorLabel, ""))
	s.NoError(validateSelector(selectorLabel, "app=web,tier in (a,b)"))
	s.NoError(validateSelector(selectorField, "status.phase=Running"))
	err := validateSelector(selectorLabel, "a===b")
	s.Require().Error(err)
	s.Contains(err.Error(), "label selector")
	err = validateSelector(selectorField, "a")
	s.Require().Error(err)
	s.Contains(err.Error(), "field selector")
}

func (s *scopeTestSuite) TestValidateGetArgs() {
	ok := GetRequest{Name: "web", Namespace: "prod", LabelSelector: "a=b", FieldSelector: "x=y", Limit: 5}
	s.NoError(validateGetArgs("pods", ok, "", false))
	s.NoError(validateGetArgs("pods", ok, outputFull, false))
	cases := []struct {
		kind    string
		req     GetRequest
		output  string
		wantErr string
	}{
		{"", ok, "", `"kind"`},
		{"pods", GetRequest{Name: "Pod_1"}, "", `"name"`},
		{"pods", GetRequest{Namespace: "../x"}, "", `"namespace"`},
		{"pods", GetRequest{LabelSelector: "a===b"}, "", "label selector"},
		{"pods", GetRequest{FieldSelector: "a"}, "", "field selector"},
		{"pods", GetRequest{Limit: -1}, "", `"limit"`},
		{"pods", ok, "verbose", `"verbose"`},
	}
	for _, tc := range cases {
		err := validateGetArgs(tc.kind, tc.req, tc.output, false)
		s.Require().Error(err, tc.wantErr)
		s.Contains(err.Error(), tc.wantErr)
	}
}

func (s *scopeTestSuite) TestValidateGetArgsProblemsOnly() {
	s.NoError(validateGetArgs("pods", GetRequest{Limit: -1, AllNamespaces: true}, "", true))
	s.NoError(validateGetArgs("pods", GetRequest{Limit: 5}, outputWide, true))
	cases := []struct {
		req     GetRequest
		output  string
		wantErr string
	}{
		{GetRequest{Name: "web"}, "", `"name"`},
		{GetRequest{Continue: "tok"}, "", `"continue"`},
		{GetRequest{}, outputFull, `"output"`},
		{GetRequest{Limit: -2}, "", `"limit"`},
	}
	for _, tc := range cases {
		err := validateGetArgs("pods", tc.req, tc.output, true)
		s.Require().Error(err, tc.wantErr)
		s.Contains(err.Error(), tc.wantErr)
		s.Contains(err.Error(), reasonInvalidArgument)
	}
	s.Error(validateGetArgs("pods", GetRequest{Limit: -1}, "", false))
}

func (s *scopeTestSuite) TestRequirePodsKind() {
	s.NoError(requirePodsKind(APIResource{Name: "pods", Version: "v1"}))
	for _, r := range []APIResource{{Name: "deployments", Group: "apps"}, {Name: "pods", Group: "metrics.k8s.io"}} {
		err := requirePodsKind(r)
		s.Require().Error(err)
		s.Contains(err.Error(), "problems_only")
	}
}

func (s *scopeTestSuite) TestParseSince() {
	d, ts, err := parseSince("90s")
	s.Require().NoError(err)
	s.Nil(ts)
	s.Equal(90*time.Second, *d)

	d, ts, err = parseSince("2026-01-02T03:04:05Z")
	s.Require().NoError(err)
	s.Nil(d)
	s.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), *ts)

	for _, bad := range []string{"", "yesterday", "-5m", "0s", "2026-01-02"} {
		d, ts, err = parseSince(bad)
		s.Error(err, bad)
		s.Nil(d)
		s.Nil(ts)
	}
}

func (s *scopeTestSuite) TestDiagnosticArgumentRules() {
	s.NoError(validateObjectArgs("pods", "web", ""))
	s.ErrorContains(validateObjectArgs("", "web", ""), "kind")
	s.ErrorContains(validateObjectArgs("pods", "", ""), "name")
	s.ErrorContains(validateObjectArgs("pods", "web", "Bad_NS"), "namespace")

	s.NoError(validateLogsArgs(logsArgs{Pod: "web", Container: "app", TailLines: 3}))
	s.ErrorContains(validateLogsArgs(logsArgs{Pod: "web", MaxLineBytes: -2}), "max_line_bytes")
	s.NoError(validateLogsArgs(logsArgs{Pod: "web", MaxLineBytes: noLineLimit}))
	s.NoError(validateLogsArgs(logsArgs{Pod: "web", MaxLineBytes: 10}))
	s.ErrorContains(validateLogsArgs(logsArgs{}), "pod")
	s.ErrorContains(validateLogsArgs(logsArgs{Pod: "web", Container: "A_B"}), "container")
	s.ErrorContains(validateLogsArgs(logsArgs{Pod: "web", Namespace: "A_B"}), "namespace")

	s.NoError(validateEventsArgs(eventsArgs{ObjectKind: "pods", ObjectName: "web"}))
	s.ErrorContains(validateEventsArgs(eventsArgs{Namespace: "A_B"}), "namespace")
	s.ErrorContains(validateEventsArgs(eventsArgs{ObjectKind: "pods", ObjectName: "A_B"}), "object_name")

	s.NoError(validateTopArgs(topArgs{Target: "nodes"}))
	s.ErrorContains(validateTopArgs(topArgs{Target: "services"}), "target")
	for _, sortBy := range []string{"", "cpu", "memory", "name"} {
		s.NoError(validateTopArgs(topArgs{Target: "pods", SortBy: sortBy}), sortBy)
	}
	for _, sortBy := range []string{"cpu", "memory", "name", "pressure"} {
		s.NoError(validateTopArgs(topArgs{Target: "nodes", SortBy: sortBy}), sortBy)
	}
	err := validateTopArgs(topArgs{Target: "pods", SortBy: "pressure"})
	s.ErrorContains(err, `sort_by "pressure" applies to target "nodes" only`)
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal("InvalidArgument", apiErr.Reason)
	s.NoError(validateTopArgs(topArgs{Target: "pods", Limit: noTopLimit}))
	s.ErrorContains(validateTopArgs(topArgs{Target: "pods", SortBy: "bogus"}), "sort_by")
	s.ErrorContains(validateTopArgs(topArgs{Target: "pods", Limit: -2}), "limit")
}

func (s *validationTestSuite) TestValidateServiceCheckArgs() {
	s.NoError(validateServiceCheckArgs(serviceCheckArgs{Service: "web"}))
	s.NoError(validateServiceCheckArgs(serviceCheckArgs{Service: "web", Namespace: "prod"}))
	for _, a := range []serviceCheckArgs{{}, {Service: "A_B"}, {Service: "web", Namespace: "A_B"}} {
		err := validateServiceCheckArgs(a)
		s.Require().Error(err, a)
		var apiErr *APIError
		s.Require().ErrorAs(err, &apiErr)
		s.Equal("InvalidArgument", apiErr.Reason)
	}
}

func (s *validationTestSuite) TestValidateDescribeArgs() {
	base := describeArgs{Kind: "nodes", Name: "n"}
	s.NoError(validateDescribeArgs(base))
	for _, n := range []int{0, noNodePodsLimit, 3} {
		base.NodePods = n
		s.NoError(validateDescribeArgs(base))
	}
	base.NodePods = -2
	err := validateDescribeArgs(base)
	s.ErrorContains(err, "node_pods")
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal(reasonInvalidArgument, apiErr.Reason)
	s.Error(validateDescribeArgs(describeArgs{Name: "n"}))
	s.Error(validateDescribeArgs(describeArgs{Kind: "pods", Name: "n", Output: "bogus"}))
}
