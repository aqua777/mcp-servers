package k8s

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type unitsSuite struct{ suite.Suite }

func TestUnitsSuite(t *testing.T) { suite.Run(t, new(unitsSuite)) }

func (s *unitsSuite) TestFormatMemoryReadable() {
	cases := map[string]struct {
		bytes int64
		want  string
	}{
		"zero":          {0, "0"},
		"300Ki":         {300 << 10, "300Ki"},
		"one byte":      {1, "1Ki"},
		"1Mi":           {1 << 20, "1Mi"},
		"423784Ki":      {423784 << 10, "414Mi"},
		"1023.6Mi":      {1073312154, "1Gi"},
		"1023.4Mi":      {1073137000, "1023Mi"},
		"1Gi":           {1 << 30, "1Gi"},
		"1.5Gi":         {1610612736, "1.5Gi"},
		"12.34Gi":       {13250438471, "12.3Gi"},
		"2Ti":           {2 << 40, "2048Gi"},
		"1Gi plus tiny": {1<<30 + 1, "1Gi"},
	}
	for name, tc := range cases {
		s.Equal(tc.want, formatMemoryReadable(tc.bytes), name)
	}
}

func (s *unitsSuite) TestFormatCPU() {
	s.Equal("0m", formatCPU(0))
	s.Equal("250m", formatCPU(250))
	s.Equal("2000m", formatCPU(2000))
}

func (s *unitsSuite) TestIsByteResource() {
	for _, name := range []string{"memory", "ephemeral-storage", "storage", "hugepages-2Mi", "hugepages-1Gi"} {
		s.True(isByteResource(name), name)
	}
	for _, name := range []string{"cpu", "pods", "nvidia.com/gpu", "Memory", "requests.storage", "hugepages", ""} {
		s.False(isByteResource(name), name)
	}
}

// TestFormatQuantity: cpu that is negative, below one millicore or too large
// to convert exactly prints its canonical text instead of a rounded value.
func (s *unitsSuite) TestFormatQuantity() {
	cases := []struct {
		name  string
		value any
		want  string
	}{
		{"memory", "22549999", "22Mi"},
		{"ephemeral-storage", "10500k", "10Mi"},
		{"memory", "2Gi", "2Gi"},
		{"memory", "1500Mi", "1500Mi"},
		{"memory", "1.5Gi", "1536Mi"},
		{"memory", "2Ti", "2Ti"},
		{"memory", "129e6", "123Mi"},
		{"memory", "300", "1Ki"},
		{"memory", "0", "0"},
		{"memory", "-1Gi", "-1Gi"},
		{"memory", "-5", "-5"},
		{"memory", "1500m", "1500m"},
		{"memory", "9999999999999999999", "9999999999999999999"},
		{"storage", "5000000000", "4.7Gi"},
		{"hugepages-2Mi", "1Gi", "1Gi"},
		{"cpu", "500m", "500m"},
		{"cpu", "2", "2"},
		{"cpu", "1500m", "1500m"},
		{"cpu", "0.5", "500m"},
		{"cpu", "11m", "11m"},
		{"cpu", "100000u", "100m"},
		{"cpu", "0", "0"},
		{"cpu", "2000m", "2"},
		{"cpu", "1e30", "1e30"},
		{"cpu", "1e18", "1e18"},
		{"cpu", "9223372036854775807", "9223372036854775807"},
		{"cpu", "9000000000000", "9000000000000"},
		{"cpu", "-1", "-1"},
		{"cpu", "-500m", "-500m"},
		{"cpu", "0.0001", "100u"},
		{"cpu", "1n", "1n"},
		{"cpu", "1500u", "1500u"},
		{"nvidia.com/gpu", "1", "1"},
		{"pods", "110", "110"},
		{"example.com/x", "1500m", "1500m"},
		{"example.com/x", "2k", "2k"},
		{"memory", "garbage", "garbage"},
		{"memory", "", ""},
		{"cpu", "garbage", "garbage"},
		{"pods", int64(3), "3"},
		{"cpu", 2.5, "2.5"},
		{"memory", nil, "<nil>"},
	}
	for _, tc := range cases {
		s.Equal(tc.want, formatQuantity(tc.name, tc.value), "%s=%v", tc.name, tc.value)
	}
}
