package transport

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// A metricNumber preserves unavailable samples in JSON without conflating them
// with zero. Internally all samples occupy a single floating-point word.
const (
	metricFloatBits = 64
	metricHistogram = "histogram"
)

type metricNumber float64

func (n metricNumber) MarshalJSON() ([]byte, error) {
	value := float64(n)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return []byte("null"), nil
	}
	return strconv.AppendFloat(nil, value, 'g', -1, metricFloatBits), nil
}

func (n *metricNumber) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		*n = metricNumber(math.NaN())
		return nil
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("decode metric sample: %w", err)
	}
	*n = metricNumber(value)
	return nil
}

type metricDefinition struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	Type   string            `json:"type"`
	key    string
}

type metricPoint struct {
	metricDefinition
	Value metricNumber `json:"value"`
	index int
}

type metricSeries struct {
	metricDefinition
	Values []metricNumber `json:"values"`
}

// readExposition consumes the application's own Prometheus text representation.
// This keeps the HTTP exporter and dashboard on the same measurement path.
func readExposition(exposition string) []metricPoint {
	kinds := make(map[string]string)
	points := make([]metricPoint, 0)
	for line := range strings.SplitSeq(exposition, "\n") {
		if declaration, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, kind, _ := strings.Cut(declaration, " ")
			kinds[name] = kind
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if point, ok := readMetricPoint(line, kinds); ok {
			points = append(points, point)
		}
	}
	return points
}

func readMetricPoint(line string, kinds map[string]string) (metricPoint, bool) {
	separator := strings.IndexByte(line, ' ')
	if end := strings.LastIndex(line, "} "); end >= 0 {
		separator = end + 1
	}
	if separator < 0 {
		return metricPoint{}, false
	}
	key := strings.Clone(line[:separator])
	value, err := strconv.ParseFloat(line[separator+1:], metricFloatBits)
	if err != nil {
		return metricPoint{}, false
	}
	name, rawLabels, hasLabels := strings.Cut(key, "{")
	labels := make(map[string]string)
	if hasLabels {
		if !strings.HasSuffix(rawLabels, "}") || !readMetricLabels(strings.TrimSuffix(rawLabels, "}"), labels) {
			return metricPoint{}, false
		}
	}
	kind := kinds[name]
	if kind == "" {
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if kinds[strings.TrimSuffix(name, suffix)] == metricHistogram {
				kind = metricHistogram
				break
			}
		}
	}
	definition := metricDefinition{Name: name, Labels: labels, Type: kind, key: key}
	return metricPoint{metricDefinition: definition, Value: metricNumber(value)}, true
}

func readMetricLabels(raw string, labels map[string]string) bool {
	for raw != "" {
		name, rest, ok := strings.Cut(raw, "=")
		if !ok || name == "" {
			return false
		}
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return false
		}
		value, err := strconv.Unquote(quoted)
		if err != nil {
			return false
		}
		labels[name] = value
		raw = rest[len(quoted):]
		if raw == "" {
			break
		}
		if raw[0] != ',' {
			return false
		}
		raw = raw[1:]
	}
	return true
}

// metricCatalog belongs to the exporter and is shared by current and historical
// admin snapshots. Numeric history budgets therefore do not include an extra
// copy of these fixed, bounded descriptors.
type metricCatalog struct {
	mu          sync.RWMutex
	definitions []metricDefinition
	indices     map[string]int
}

const maxMetricCatalogSize = 8192

func newMetricCatalog() *metricCatalog {
	return &metricCatalog{indices: make(map[string]int)}
}

func (c *metricCatalog) intern(points []metricPoint) ([]metricPoint, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	retained := points[:0]
	for _, point := range points {
		index, present := c.indices[point.key]
		if !present {
			if len(c.definitions) == maxMetricCatalogSize {
				continue
			}
			index = len(c.definitions)
			c.indices[point.key] = index
			c.definitions = append(c.definitions, point.metricDefinition)
		}
		point.index = index
		point.metricDefinition = c.definitions[index]
		retained = append(retained, point)
	}
	return retained, len(c.definitions)
}

func (c *metricCatalog) snapshot() []metricDefinition {
	c.mu.RLock()
	defer c.mu.RUnlock()
	// Descriptors are immutable after publication. Only the slice header is
	// copied, so a concurrent append cannot change existing entries.
	return slices.Clip(c.definitions)
}
