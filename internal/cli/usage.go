package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

func extractPrompt(args []string) string {
	for i, arg := range args {
		if arg == "--" {
			rest := args[i+1:]
			if len(rest) == 0 {
				return ""
			}
			return strings.Join(rest, " ")
		}
	}
	return ""
}

const exitInterrupted = 130

const exitTurnFailed = 1

var stdout io.Writer = os.Stdout

var stderrw io.Writer = os.Stderr

var exitProcess = os.Exit

type exitPanic int

var (
	exitMu    sync.Mutex
	exitHooks []func()
)

func atExit(f func()) {
	exitMu.Lock()
	defer exitMu.Unlock()
	exitHooks = append(exitHooks, f)
}

func exitNow(code int) { panic(exitPanic(code)) }

func exitAt(code int) {
	exitMu.Lock()
	hooks := exitHooks
	exitHooks = nil
	exitMu.Unlock()
	for i := len(hooks) - 1; i >= 0; i-- {
		hooks[i]()
	}
	exitProcess(code)
}

func RecoverExit() {
	if rec := recover(); rec != nil {
		if code, ok := rec.(exitPanic); ok {
			exitAt(int(code))
			return
		}
		panic(rec)
	}
}

func die(format string, args ...interface{}) {
	fmt.Fprintf(stderrw, "error: "+format+"\n", args...)
	exitNow(1)
}

func dieUsage(format string, args ...interface{}) {
	fmt.Fprintf(stderrw, "error: "+format+"\n", args...)
	exitNow(2)
}
