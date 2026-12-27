//go:build !linux

package transport

import "math"

func processResources(_ string) (cpu, rss, free, total float64) {
	return math.NaN(), math.NaN(), math.NaN(), math.NaN()
}
