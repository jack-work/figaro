package boot

import (
	"os"
	"strconv"
	"strings"
	"time"
)

const userHZ = 100

func processStartedAfter(pid int, t time.Time) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return false
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return false
	}
	up, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(string(up), " ")
	uptime, err := strconv.ParseFloat(first, 64)
	if err != nil {
		return false
	}
	age := time.Duration((uptime - float64(ticks)/userHZ) * float64(time.Second))
	return time.Since(t) > age+time.Second
}
