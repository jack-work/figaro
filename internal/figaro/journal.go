package figaro

import (
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type journal struct {
	log     arialog.Log[message.Message]
	publish func()
}

func (j *journal) Append(e arialog.Entry[message.Message]) (arialog.Entry[message.Message], error) {
	out, err := j.log.Append(e)
	if err != nil {
		return out, err
	}
	if j.publish != nil {
		j.publish()
	}
	return out, nil
}

func (j *journal) Read() []arialog.Entry[message.Message] { return j.log.Read() }

var _ interface {
	Append(arialog.Entry[message.Message]) (arialog.Entry[message.Message], error)
} = (*journal)(nil)

func (a *Agent) writer() *journal {
	if a.journal == nil {
		a.journal = a.newJournal(a.figLog)
	}
	return a.journal
}

func (a *Agent) newJournal(log arialog.Log[message.Message]) *journal {
	return &journal{
		log: log,
		publish: func() {
			if a.proj == nil || a.ariaSrv == nil || a.gov == nil {
				return
			}
			a.emitDelta(a.composeTurn(nil))
		},
	}
}
