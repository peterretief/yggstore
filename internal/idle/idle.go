// Package idle tells whether the machine has been idle: background work
// that can wait (refetching old mail) runs only then, so it never competes
// with what people are doing.
package idle

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// Busy is how much of the CPU, from 0 to 1, counts as in use: below it,
// the machine is idle.
const Busy = 0.25

// Sampler compares the machine's CPU time between calls.
type Sampler struct {
	mu          sync.Mutex
	total, idle uint64
}

// Idle says whether the CPU was used less than Busy since the last call,
// and the load average is below half the CPUs. The first call, with nothing
// to compare, says no. Where there is no /proc (not Linux) it says yes.
func (s *Sampler) Idle() bool {
	total, idle, ok := readStat()
	if !ok {
		return true
	}
	s.mu.Lock()
	prevTotal, prevIdle := s.total, s.idle
	s.total, s.idle = total, idle
	s.mu.Unlock()
	if prevTotal == 0 || total <= prevTotal {
		return false
	}
	used := 1 - float64(idle-prevIdle)/float64(total-prevTotal)
	return used < Busy && loadAvg() < float64(runtime.NumCPU())/2
}

// readStat is the machine's total and idle (with I/O wait) CPU time.
func readStat() (total, idle uint64, ok bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	return parseStat(string(data))
}

func parseStat(s string) (total, idle uint64, ok bool) {
	line, _, _ := strings.Cut(s, "\n")
	f := strings.Fields(line)
	if len(f) < 5 || f[0] != "cpu" {
		return 0, 0, false
	}
	for i, v := range f[1:] {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		if i >= 7 { // steal, guest...: guest is counted in user already
			break
		}
		total += n
		if i == 3 || i == 4 { // idle, iowait
			idle += n
		}
	}
	return total, idle, true
}

func loadAvg() float64 {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(data))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}
