package observe

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

const (
	counter   = "counter"
	gauge     = "gauge"
	histogram = "histogram"

	// The SDK defines this key internally in sdk/metric/internal/aggregate/limit.go.
	sdkOverflowKey = "otel.metric.overflow"
)

var (
	escapeHelp  = strings.NewReplacer("\\", "\\\\", "\n", "\\n")
	escapeLabel = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n")
	validFamily = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	validLabel  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	errFamily   = errors.New("invalid metric family")

	exportedOverflowSet = attribute.NewSet(attribute.Bool(overflowLabel, true))
)

type series struct {
	scope   string
	attrs   attribute.Set
	value   string
	bounds  []float64
	buckets []uint64
	count   uint64
}

type family struct {
	name, kind, help, scope string
	labels                  []string
	labelScope              string
	points                  []series
}

func familyName(name, unit, kind string) string {
	if !strings.Contains(name, ".") {
		return name
	}
	name = strings.ReplaceAll(name, ".", "_")
	base, total := strings.CutSuffix(name, "_total")
	suffix := ""
	switch unit {
	case "s":
		suffix = "_seconds"
	case "By":
		suffix = "_bytes"
	}
	if !strings.HasSuffix(base, suffix) {
		base += suffix
	}
	if total || kind == counter {
		base += "_total"
	}
	return base
}

func number[N int64 | float64](v N) string {
	if n, ok := any(v).(int64); ok {
		return strconv.FormatInt(n, 10)
	}
	return strconv.FormatFloat(float64(v), 'g', -1, 64)
}

func scalarPoints[N int64 | float64](points []metricdata.DataPoint[N]) []series {
	out := make([]series, len(points))
	for i, p := range points {
		out[i] = series{attrs: p.Attributes, value: number(p.Value)}
	}
	return out
}

func histPoints[N int64 | float64](points []metricdata.HistogramDataPoint[N]) []series {
	out := make([]series, len(points))
	for i, p := range points {
		out[i] = series{attrs: p.Attributes, value: number(p.Sum), count: p.Count, buckets: p.BucketCounts, bounds: p.Bounds}
	}
	return out
}

func sumKind(monotonic bool) string {
	if monotonic {
		return counter
	}
	return gauge
}

func instrument(data metricdata.Aggregation) (string, []series) {
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		return sumKind(d.IsMonotonic), scalarPoints(d.DataPoints)
	case metricdata.Sum[float64]:
		return sumKind(d.IsMonotonic), scalarPoints(d.DataPoints)
	case metricdata.Gauge[int64]:
		return gauge, scalarPoints(d.DataPoints)
	case metricdata.Gauge[float64]:
		return gauge, scalarPoints(d.DataPoints)
	case metricdata.Histogram[int64]:
		return histogram, histPoints(d.DataPoints)
	case metricdata.Histogram[float64]:
		return histogram, histPoints(d.DataPoints)
	default:
		return "", nil
	}
}

func (f *family) add(scope, kind string, points []series) error {
	if len(points) > 0 && f.kind != kind {
		return fmt.Errorf("%w %q: scopes %q and %q have conflicting types", errFamily, f.name, f.scope, scope)
	}
	for _, p := range points {
		if isSDKOverflow(p.attrs) {
			// The overflow aggregate has its own label, independent of the instrument's schema.
			p.attrs = exportedOverflowSet
		} else if err := f.checkInstrumentLabels(scope, p.attrs); err != nil {
			return err
		}
		p.scope = scope
		f.points = append(f.points, p)
	}
	return nil
}

func isSDKOverflow(attrs attribute.Set) bool {
	if attrs.Len() != 1 {
		return false
	}
	marker, _ := attrs.Get(0)
	return marker.Key == sdkOverflowKey && marker.Value.Type() == attribute.BOOL && marker.Value.AsBool()
}

func (f *family) checkInstrumentLabels(scope string, attrs attribute.Set) error {
	labels := make([]string, 0, attrs.Len())
	for it := attrs.Iter(); it.Next(); {
		name := string(it.Attribute().Key)
		if !validLabel.MatchString(name) || name == overflowLabel || (f.kind == histogram && name == "le") {
			return fmt.Errorf("%w %q: label %q from scope %q", errFamily, f.name, name, scope)
		}
		labels = append(labels, name)
	}
	if f.labels == nil {
		f.labels, f.labelScope = labels, scope
	} else if !slices.Equal(f.labels, labels) {
		return fmt.Errorf("%w %q: scopes %q and %q have conflicting labels", errFamily, f.name, f.labelScope, scope)
	}
	return nil
}

func writeFamilies(w io.Writer, rm metricdata.ResourceMetrics, keep func(string) bool) error {
	families := make(map[string]*family)
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			kind, points := instrument(m.Data)
			name := familyName(m.Name, m.Unit, kind)
			if keep != nil && !keep(name) {
				continue
			}
			if kind == "" || !validFamily.MatchString(name) {
				return fmt.Errorf("%w %q from scope %q: name or aggregation %T", errFamily, name, sm.Scope.Name, m.Data)
			}
			f := families[name]
			if f == nil {
				f = &family{name: name, scope: sm.Scope.Name, kind: kind, help: m.Description}
				families[name] = f
			} else if m.Description < f.help {
				// Scope iteration order must not select the HELP line.
				f.help = m.Description
			}
			if err := f.add(sm.Scope.Name, kind, points); err != nil {
				return err
			}
		}
	}
	var text strings.Builder
	for _, name := range slices.Sorted(maps.Keys(families)) {
		f := families[name]
		if err := f.prepare(families); err != nil {
			return err
		}
		f.write(&text)
	}
	if _, err := io.WriteString(w, text.String()); err != nil {
		return fmt.Errorf("write metrics text: %w", err)
	}
	return nil
}

func compareSeries(a, b series) int {
	for i := range min(a.attrs.Len(), b.attrs.Len()) {
		x, _ := a.attrs.Get(i)
		y, _ := b.attrs.Get(i)
		if n := cmp.Compare(x.Key, y.Key); n != 0 {
			return n
		}
		if n := cmp.Compare(x.Value.String(), y.Value.String()); n != 0 {
			return n
		}
	}
	return cmp.Compare(a.attrs.Len(), b.attrs.Len())
}

// prepare checks the identities the receiver sees after removing scopes and
// converting attribute values to their Prometheus string representation.
func (f *family) prepare(families map[string]*family) error {
	if f.kind == histogram {
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if other := families[f.name+suffix]; other != nil {
				return fmt.Errorf("%w %q from scope %q: histogram %q from scope %q owns this sample name",
					errFamily, other.name, other.scope, f.name, f.scope)
			}
		}
	}
	slices.SortFunc(f.points, compareSeries)
	for i := 1; i < len(f.points); i++ {
		a, b := f.points[i-1], f.points[i]
		if compareSeries(a, b) == 0 {
			return fmt.Errorf("%w %q: scopes %q and %q emit the same series", errFamily, f.name, a.scope, b.scope)
		}
	}
	return nil
}

func (f *family) write(out *strings.Builder) {
	fmt.Fprintf(out, "# HELP %s %s\n# TYPE %s %s\n", f.name, escapeHelp.Replace(f.help), f.name, f.kind)
	for _, p := range f.points {
		labels := make([]string, 0, p.attrs.Len()+1)
		for it := p.attrs.Iter(); it.Next(); {
			kv := it.Attribute()
			labels = append(labels, string(kv.Key)+`="`+escapeLabel.Replace(kv.Value.String())+`"`)
		}
		if f.kind != histogram {
			sample(out, f.name, labels, p.value)
			continue
		}
		var count uint64
		for i, bound := range p.bounds {
			count += p.buckets[i]
			sample(out, f.name+"_bucket", append(labels, `le="`+number(bound)+`"`), strconv.FormatUint(count, 10))
		}
		total := strconv.FormatUint(p.count, 10)
		sample(out, f.name+"_bucket", append(labels, `le="+Inf"`), total)
		sample(out, f.name+"_sum", labels, p.value)
		sample(out, f.name+"_count", labels, total)
	}
}

func sample(out *strings.Builder, name string, labels []string, value string) {
	out.WriteString(name)
	if len(labels) != 0 {
		out.WriteByte('{')
		out.WriteString(strings.Join(labels, ","))
		out.WriteByte('}')
	}
	out.WriteByte(' ')
	out.WriteString(value)
	out.WriteByte('\n')
}
