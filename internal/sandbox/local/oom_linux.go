//go:build linux

package local

import "os/exec"

var oomScoreAdj = "/proc/self/oom_score_adj"

func toolArgv(command string) []string {
	bash, err := exec.LookPath(bashPath())
	if err != nil {
		return []string{bashPath(), "-c", command}
	}
	raise := `raise() { local v; read -r v <` + oomScoreAdj + ` && v=$((v+300)) && echo $((v>1000?1000:v)) >` + oomScoreAdj + `; }; raise 2>/dev/null; exec -a "$0" "$@"`
	return []string{bashPath(), "-p", "-c", raise, bashPath(), bash, "-c", command}
}
