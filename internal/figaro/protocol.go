package figaro

import (
	"github.com/jack-work/jkrpc"
)

var _ Figaro = (*Agent)(nil)
var _ AgentServer = (*Agent)(nil)
var _ Notifier = (*jkrpc.Server)(nil)
