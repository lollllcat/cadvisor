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
	"sort"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// sampleDesc is a cached *prometheus.Desc together with the order its label
// pairs have to be written in.
//
// The registry needs every sample's label pairs sorted by name.
// prometheus.NewConstMetric gets there by allocating a pair, a name and a
// value per label and sorting them, for every sample. The names of a desc
// never change, so their sorted order is computed once here and a sample only
// has to place its values (see containerSample.Write).
type sampleDesc struct {
	desc *prometheus.Desc
	// names[i] is the i-th label name in sorted order.
	names []*string
	// from[i] is where the value for names[i] sits in a sample's label
	// values: the container's base values followed by the metric's own.
	from []int
	// fallback is set when client_golang rejects the desc. Samples for it
	// then go through prometheus.MustNewConstMetric, as they always did.
	fallback bool
}

// newSampleDesc pairs desc with the label names it was built from, in the
// order the desc got them.
func newSampleDesc(desc *prometheus.Desc, labelNames []string) *sampleDesc {
	d := &sampleDesc{
		desc:  desc,
		names: make([]*string, len(labelNames)),
		from:  make([]int, len(labelNames)),
	}
	for i := range d.from {
		d.from[i] = i
	}
	sort.Slice(d.from, func(a, b int) bool { return labelNames[d.from[a]] < labelNames[d.from[b]] })
	for i, at := range d.from {
		name := labelNames[at]
		d.names[i] = &name
	}
	// A desc client_golang would refuse (bad or duplicate label names) keeps
	// client_golang's own handling.
	if _, err := prometheus.NewConstMetric(desc, prometheus.GaugeValue, 0, make([]string, len(labelNames))...); err != nil {
		d.fallback = true
	}
	return d
}

// sample returns a metric for one value without a timestamp. base and extra
// are the label values, base first; neither may be modified afterwards.
func (d *sampleDesc) sample(valueType prometheus.ValueType, value float64, base, extra []string) prometheus.Metric {
	if d.useConstMetric(valueType, base, extra) {
		return prometheus.MustNewConstMetric(d.desc, valueType, value, joinValues(base, extra)...)
	}
	return &containerSample{d: d, valueType: valueType, value: value, base: base, extra: extra}
}

// sampleAt is sample with an explicit timestamp.
func (d *sampleDesc) sampleAt(timestamp time.Time, valueType prometheus.ValueType, value float64, base, extra []string) prometheus.Metric {
	if d.useConstMetric(valueType, base, extra) {
		return prometheus.NewMetricWithTimestamp(timestamp,
			prometheus.MustNewConstMetric(d.desc, valueType, value, joinValues(base, extra)...))
	}
	return &containerSample{d: d, valueType: valueType, value: value, base: base, extra: extra, timestamp: timestamp, hasTimestamp: true}
}

// useConstMetric reports whether a sample has to go through client_golang:
// whenever client_golang would not accept it as is (a rejected desc, a wrong
// number of label values, an unknown value type), so that it reacts exactly
// as before.
func (d *sampleDesc) useConstMetric(valueType prometheus.ValueType, base, extra []string) bool {
	if d.fallback || len(base)+len(extra) != len(d.from) {
		return true
	}
	switch valueType {
	case prometheus.CounterValue, prometheus.GaugeValue, prometheus.UntypedValue:
		return false
	}
	return true
}

func joinValues(base, extra []string) []string {
	return append(base[:len(base):len(base)], extra...)
}

// containerSample is one sample of a container metric. It writes the same
// protobuf as prometheus.NewConstMetric (wrapped in NewMetricWithTimestamp
// when it has a timestamp) for the same desc, value and label values.
type containerSample struct {
	d            *sampleDesc
	valueType    prometheus.ValueType
	value        float64
	base, extra  []string
	timestamp    time.Time
	hasTimestamp bool
}

func (s *containerSample) Desc() *prometheus.Desc { return s.d.desc }

func (s *containerSample) Write(out *dto.Metric) error {
	// Two allocations for all label pairs: the pairs and the pointers to
	// them. Names point at the desc's strings and values at the sample's.
	pairs := make([]dto.LabelPair, len(s.d.from))
	labels := make([]*dto.LabelPair, len(pairs))
	for i, at := range s.d.from {
		pairs[i].Name = s.d.names[i]
		if at < len(s.base) {
			pairs[i].Value = &s.base[at]
		} else {
			pairs[i].Value = &s.extra[at-len(s.base)]
		}
		labels[i] = &pairs[i]
	}
	out.Label = labels

	value := s.value
	switch s.valueType {
	case prometheus.CounterValue:
		out.Counter = &dto.Counter{Value: &value}
	case prometheus.GaugeValue:
		out.Gauge = &dto.Gauge{Value: &value}
	case prometheus.UntypedValue:
		out.Untyped = &dto.Untyped{Value: &value}
	}
	if s.hasTimestamp {
		ms := s.timestamp.Unix()*1000 + int64(s.timestamp.Nanosecond()/1000000)
		out.TimestampMs = &ms
	}
	return nil
}
