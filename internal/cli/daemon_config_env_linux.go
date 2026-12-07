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
	env := pickConfigEnv(data)
	if cwd, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd"); err == nil {
		env[daemonCwdKey] = cwd
	}
	return env, true
}
