// Copyright 2026 Google Inc. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func writeMetric(t *testing.T, m prometheus.Metric) *dto.Metric {
	t.Helper()
	out := &dto.Metric{}
	require.NoError(t, m.Write(out))
	return out
}

// TestContainerSampleMatchesConstMetric checks that a containerSample writes
// exactly what the client_golang const metric it replaces writes.
func TestContainerSampleMatchesConstMetric(t *testing.T) {
	ts := time.Unix(1395066363, 123456789)
	tests := []struct {
		name      string
		base      []string // base label names, in the order the desc gets them
		extra     []string // the metric's own label names
		valueType prometheus.ValueType
		timestamp bool
	}{
		{name: "gauge, names already sorted", base: []string{"id", "image", "name"}, valueType: prometheus.GaugeValue},
		{name: "gauge, names out of order", base: []string{"name", "zone_name", "id", "image"}, valueType: prometheus.GaugeValue},
		{name: "counter with an extra label that sorts first", base: []string{"id", "name"}, extra: []string{"cpu"}, valueType: prometheus.CounterValue, timestamp: true},
		{name: "counter with extra labels that interleave", base: []string{"container_label_x", "id", "name"}, extra: []string{"interface", "a", "zz"}, valueType: prometheus.CounterValue, timestamp: true},
		{name: "untyped", base: []string{"b", "a"}, extra: []string{"c"}, valueType: prometheus.UntypedValue, timestamp: true},
		{name: "no labels", valueType: prometheus.GaugeValue, timestamp: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			names := append(append([]string{}, tt.base...), tt.extra...)
			desc := prometheus.NewDesc("container_test_metric", "help", names, nil)
			baseValues := make([]string, len(tt.base))
			for i, n := range tt.base {
				baseValues[i] = "value-of-" + n
			}
			extraValues := make([]string, len(tt.extra))
			for i, n := range tt.extra {
				extraValues[i] = "value-of-" + n
			}

			want := prometheus.MustNewConstMetric(desc, tt.valueType, 42.5, append(append([]string{}, baseValues...), extraValues...)...)
			d := newSampleDesc(desc, names)
			require.False(t, d.fallback)
			var got prometheus.Metric
			if tt.timestamp {
				want = prometheus.NewMetricWithTimestamp(ts, want)
				got = d.sampleAt(ts, tt.valueType, 42.5, baseValues, extraValues)
			} else {
				got = d.sample(tt.valueType, 42.5, baseValues, extraValues)
			}

			require.IsType(t, &containerSample{}, got, "a valid sample must not go through client_golang")
			assert.Same(t, desc, got.Desc())
			wantPB, gotPB := writeMetric(t, want), writeMetric(t, got)
			assert.True(t, proto.Equal(wantPB, gotPB), "want %v\n got %v", wantPB, gotPB)
		})
	}
}

// TestSampleDescKeepsClientGolangFailures checks that everything client_golang
// rejects is still handed to it, so it fails the way it always did.
func TestSampleDescKeepsClientGolangFailures(t *testing.T) {
	names := []string{"id", "name"}
	valid := newSampleDesc(prometheus.NewDesc("container_test_metric", "help", names, nil), names)

	t.Run("wrong number of label values", func(t *testing.T) {
		assert.Panics(t, func() { valid.sample(prometheus.GaugeValue, 1, []string{"only-one"}, nil) })
		assert.Panics(t, func() { valid.sampleAt(time.Now(), prometheus.GaugeValue, 1, []string{"a", "b"}, []string{"c"}) })
	})
	t.Run("unknown value type", func(t *testing.T) {
		assert.Panics(t, func() { valid.sample(prometheus.ValueType(99), 1, []string{"a", "b"}, nil) })
	})
	t.Run("desc rejected by client_golang", func(t *testing.T) {
		dup := []string{"id", "id"}
		d := newSampleDesc(prometheus.NewDesc("container_test_metric", "help", dup, nil), dup)
		require.True(t, d.fallback)
		assert.Panics(t, func() { d.sample(prometheus.GaugeValue, 1, []string{"a", "b"}, nil) })
	})
}

// TestContainerSampleDoesNotShareValues checks that samples built from the
// same base values and different extra values stay independent.
func TestContainerSampleDoesNotShareValues(t *testing.T) {
	names := []string{"id", "cpu"}
	d := newSampleDesc(prometheus.NewDesc("container_test_metric", "help", names, nil), names)
	base := make([]string, 1, 8) // spare capacity: an append must not write into it
	base[0] = "c1"
	first := d.sample(prometheus.GaugeValue, 1, base, []string{"cpu00"})
	second := d.sample(prometheus.GaugeValue, 2, base, []string{"cpu01"})

	label := func(m prometheus.Metric, name string) string {
		for _, lp := range writeMetric(t, m).GetLabel() {
			if lp.GetName() == name {
				return lp.GetValue()
			}
		}
		return ""
	}
	assert.Equal(t, "cpu00", label(first, "cpu"))
	assert.Equal(t, "cpu01", label(second, "cpu"))
	assert.Equal(t, "c1", label(first, "id"))
}

type singleMetricCollector struct{ m prometheus.Metric }

func (c singleMetricCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.m.Desc() }
func (c singleMetricCollector) Collect(ch chan<- prometheus.Metric) { ch <- c.m }

// TestContainerSampleInvalidUTF8IsRejectedByRegistry pins the one place where
// a containerSample behaves differently from a const metric: a label value
// that is not valid UTF-8 no longer panics while the sample is built; the
// registry rejects that one sample when it gathers.
func TestContainerSampleInvalidUTF8IsRejectedByRegistry(t *testing.T) {
	names := []string{"id"}
	d := newSampleDesc(prometheus.NewDesc("container_test_metric", "help", names, nil), names)
	var m prometheus.Metric
	require.NotPanics(t, func() { m = d.sample(prometheus.GaugeValue, 1, []string{"bad\xff"}, nil) })

	reg := prometheus.NewRegistry()
	require.NoError(t, reg.Register(singleMetricCollector{m: m}))
	mfs, err := reg.Gather()
	require.ErrorContains(t, err, "not utf8")
	assert.Empty(t, mfs)
}
