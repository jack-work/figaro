package cli

import (
	"os"
	"strconv"
)

func readDaemonConfigEnv() (map[string]string, bool) {
	pid, err := liveDaemonPID()
	if err != nil || pid <= 0 {
		return nil, false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return nil, false
	}
	return pickConfigEnv(data), true
}
