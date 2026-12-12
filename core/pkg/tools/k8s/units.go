package k8s

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// formatCPU renders millicores like "250m".
func formatCPU(milli int64) string { return fmt.Sprintf("%dm", milli) }

// formatMemoryReadable renders bytes as Ki/Mi/Gi text, used by top and
// describe at standard.
//
//	bytes < 1 Mi:         whole Ki, rounded up ("300Ki"); 0 is "0"
//	1 Mi <= bytes < 1 Gi: whole Mi, rounded to nearest ("414Mi"); a value whose
//	                      rounded Mi is 1024 is "1Gi"
//	bytes >= 1 Gi:        Gi with one decimal, a trailing ".0" dropped
//	                      ("1Gi", "1.5Gi", "12.3Gi")
//
// Args:
//
//	bytes: non-negative byte count
//
// Returns:
//
//	the text
func formatMemoryReadable(bytes int64) string {
	const ki, mi, gi = int64(1) << 10, int64(1) << 20, int64(1) << 30
	switch {
	case bytes == 0:
		return "0"
	case bytes < mi:
		return fmt.Sprintf("%dKi", (bytes+ki-1)/ki)
	case bytes < gi:
		if m := (bytes + mi/2) / mi; m < 1024 {
			return fmt.Sprintf("%dMi", m)
		}
		return "1Gi"
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(bytes)/float64(gi)), ".0") + "Gi"
}

// binarySuffixes are the canonical suffixes of binary SI quantities.
var binarySuffixes = []string{"Ki", "Mi", "Gi", "Ti", "Pi", "Ei"}

// isByteResource reports whether the resource name is a byte quantity:
// "memory", "ephemeral-storage", "storage", or any name with the prefix
// "hugepages-". Names are compared exactly.
//
// Args:
//
//	name: resource name such as "memory" or "nvidia.com/gpu"
//
// Returns:
//
//	true for byte quantities
func isByteResource(name string) bool {
	switch name {
	case "memory", "ephemeral-storage", "storage":
		return true
	}
	return strings.HasPrefix(name, "hugepages-")
}

// hasBinarySuffix reports whether text ends in Ki, Mi, Gi, Ti, Pi or Ei.
func hasBinarySuffix(text string) bool {
	for _, suffix := range binarySuffixes {
		if strings.HasSuffix(text, suffix) {
			return true
		}
	}
	return false
}

// maxExactCores bounds the cpu values converted to millicores, so that both
// the millicore and the microcore count fit in an int64.
var maxExactCores = resource.MustParse("9000000000000")

// exactMilli returns the millicore count of q when q is a non-negative number
// of whole millicores within maxExactCores; it reports false for negative,
// sub-millicore and overflowing values.
func exactMilli(q resource.Quantity) (int64, bool) {
	if q.Sign() < 0 || q.Cmp(maxExactCores) > 0 {
		return 0, false
	}
	milli := q.MilliValue()
	return milli, q.ScaledValue(resource.Micro) == milli*1000
}

// formatQuantity renders one resource quantity of a Pod container for
// describe at standard.
//
//	value is not a string:        fmt.Sprint(value)
//	value does not parse with
//	  resource.ParseQuantity:     the text unchanged
//	name == "cpu":                "0" for zero; "<n>" (cores) when the value is a
//	                              whole number of cores; else "<n>m" millicores
//	                              ("11m", "500m", "1500m", "2"); a negative,
//	                              sub-millicore or overflowing value gives the
//	                              canonical text
//	isByteResource(name):         when the canonical text of the parsed quantity
//	                              (Quantity.String()) ends in Ki, Mi, Gi, Ti, Pi or
//	                              Ei, that canonical text ("2Gi", "1500Mi");
//	                              otherwise formatMemoryReadable of the byte value
//	                              ("22549999" -> "22Mi", "10500k" -> "10Mi"); a
//	                              negative or overflowing value gives the
//	                              canonical text
//	any other name:               the canonical text of the parsed quantity
//
// Args:
//
//	name: resource name
//	value: the quantity as found in spec.containers[].resources
//
// Returns:
//
//	the display text; never empty for a non-empty input
func formatQuantity(name string, value any) string {
	text, isString := value.(string)
	if !isString {
		return fmt.Sprint(value)
	}
	q, err := resource.ParseQuantity(text)
	if err != nil {
		return text
	}
	switch {
	case name == "cpu":
		milli, exact := exactMilli(q)
		if !exact {
			return q.String()
		}
		if milli%1000 == 0 {
			return fmt.Sprintf("%d", milli/1000)
		}
		return formatCPU(milli)
	case isByteResource(name):
		canonical := q.String()
		if hasBinarySuffix(canonical) {
			return canonical
		}
		if bytes, ok := q.AsInt64(); ok && bytes >= 0 {
			return formatMemoryReadable(bytes)
		}
		return canonical
	}
	return q.String()
}
