// SPDX-License-Identifier: GPL-3.0-or-later

// Package audio moves sound between the radio's 16 kHz stream and virtual sound
// devices of the operating system, at 48 kHz.
package audio

import "math"

const phases = 256

type frame [2]float32

// resampler is a windowed-sinc converter whose ratio may change while it runs.
type resampler struct {
	half  int         // filter reach in input samples, to each side
	table [][]float32 // phases+1 filters
	step  float64     // input samples per output sample
	in    []frame
	pos   float64 // place of the next output sample in in
}

// newResampler converts by step input samples per output sample. The pass band
// ends a little below half of the lower rate.
func newResampler(step float64) *resampler {
	cut := 0.92 / math.Max(1, step) // relative to half the input rate
	half := int(math.Ceil(24 * math.Max(1, step)))
	r := &resampler{half: half, step: step, table: make([][]float32, phases+1)}
	for p := range r.table {
		f, sum := make([]float64, 2*half), 0.0
		for i := range f {
			x := float64(i-half+1) - float64(p)/phases // distance from the output sample
			if w := x / float64(half); math.Abs(w) < 1 {
				f[i] = cut * sinc(cut*x) * (0.42 + 0.5*math.Cos(math.Pi*w) + 0.08*math.Cos(2*math.Pi*w))
			}
			sum += f[i]
		}
		r.table[p] = make([]float32, 2*half)
		for i := range f {
			r.table[p][i] = float32(f[i] / sum)
		}
	}
	r.reset()
	return r
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

func (r *resampler) reset() {
	r.in = make([]frame, r.half) // silence before the first sample
	r.pos = float64(r.half)
}

func (r *resampler) write(in []frame) { r.in = append(r.in, in...) }

// next gives one output sample, or false when it needs more input.
func (r *resampler) next() (frame, bool) {
	i := int(r.pos)
	if i+r.half >= len(r.in) {
		if drop := i - r.half; drop > 0 {
			r.in = r.in[:copy(r.in, r.in[drop:])]
			r.pos -= float64(drop)
		}
		return frame{}, false
	}
	ph := (r.pos - float64(i)) * phases
	p := int(ph)
	t := float32(ph - float64(p))
	a, b := r.table[p], r.table[p+1]
	var l, rr float32
	for k, s := range r.in[i-r.half+1 : i+r.half+1] {
		c := a[k] + t*(b[k]-a[k])
		l += c * s[0]
		rr += c * s[1]
	}
	r.pos += r.step
	return frame{l, rr}, true
}
