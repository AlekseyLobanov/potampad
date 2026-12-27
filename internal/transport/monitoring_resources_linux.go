//go:build linux

package transport

import (
	"math"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func processResources(diskPath string) (cpu, rss, free, total float64) {
	cpu, rss, free, total = math.NaN(), math.NaN(), math.NaN(), math.NaN()
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		cpu = float64(usage.Utime.Nano()+usage.Stime.Nano()) / float64(time.Second)
	}
	const residentField = 1
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > residentField {
			if residentPages, err := strconv.ParseUint(fields[residentField], 10, 64); err == nil {
				rss = float64(residentPages) * float64(os.Getpagesize())
			}
		}
	}
	var disk syscall.Statfs_t
	if syscall.Statfs(diskPath, &disk) == nil {
		free = float64(disk.Bavail) * float64(disk.Bsize)
		total = float64(disk.Blocks) * float64(disk.Bsize)
	}
	return cpu, rss, free, total
}
