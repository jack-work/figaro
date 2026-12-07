//go:build windows

package cli

import "syscall"

func editorProcAttr() *syscall.SysProcAttr { return nil }

func reclaimTerminal() {}
