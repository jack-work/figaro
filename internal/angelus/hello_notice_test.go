package angelus

import (
	"fmt"

	"github.com/jack-work/figaro/api/rpc"
)

// helloNotice is what a 0.104 client says first: without it a connection is
// a 0.103 client and hears the previous protocol's names.
var helloNotice = []byte(fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":{"version":%d}}`+"\n", rpc.MethodHello, rpc.ProtocolVersion))
