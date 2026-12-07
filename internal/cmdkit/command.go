package cmdkit

import "io"

type Command struct {
	Name    string
	Aliases []string
	Group   string
	Short   string
	Long    string

	Usage string

	Hidden  bool
	ArgsMin int

	ArgsMax int

	Flags []FlagDef
	Run   func(ctx *RunContext) error

	Live LiveFunc

	PassRaw bool

	CompleteFlags []FlagDef

	CompleteArgs func(ctx *CompleteContext) []string
}

type CompleteContext struct {
	Args []string

	Current string

	Describe bool

	PastSeparator bool

	Extra interface{}
}

type FlagDef struct {
	Long        string
	Short       string
	Description string

	IsBool bool

	Default string

	Subwords []string
	Repeats  bool
}

type RunContext struct {
	Args           []string
	Flags          map[string]string
	RawArgs        []string
	AfterSeparator []string
	Extra          interface{}

	In       io.Reader
	Out, Err io.Writer

	Router *Router
}

func (c *RunContext) Help(name string) bool {
	if c.Router == nil {
		return false
	}
	cmd, ok := c.Router.Command(name)
	if !ok {
		return false
	}
	c.Router.PrintCommandHelp(cmd)
	return true
}

func (c *RunContext) Flag(name string) string {
	return c.Flags[name]
}

func (c *RunContext) HasFlag(name string) bool {
	_, ok := c.Flags[name]
	return ok
}

func (c *RunContext) BoolFlag(name string) bool {
	v, ok := c.Flags[name]
	return ok && v != "false"
}

type LiveView interface {
	Close()
}

type ScreenView interface {
	LiveView
	Rows(w, h int) []string
}

type LiveFunc func(ctx *RunContext) (LiveView, error)
