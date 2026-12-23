package provider

import (
	"bytes"
	"context"
	"io"
	"net/http"
)

type BodyFunc func(io.Writer) error

type RequestBody struct {
	fn     BodyFunc
	buffer []byte
}

func NewRequestBody(fn BodyFunc, streamed bool) (*RequestBody, error) {
	if streamed {
		return &RequestBody{fn: fn}, nil
	}
	var buf bytes.Buffer
	if err := fn(&buf); err != nil {
		return nil, err
	}
	return &RequestBody{buffer: buf.Bytes()}, nil
}

func (b *RequestBody) Attach(req *http.Request) {
	ctx := req.Context()
	if cut := context.Cause(ctx); cut != nil {
		pr, pw := io.Pipe()
		_ = pw.CloseWithError(cut)
		req.Body = pr
		req.GetBody = nil
		req.ContentLength = -1
		return
	}
	a := attemptOf(ctx)
	if a != nil {
		a.started.Store(true)
	}
	if b.fn == nil {
		req.Body = io.NopCloser(bytes.NewReader(b.buffer))
		req.ContentLength = int64(len(b.buffer))
		buf := b.buffer
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(buf)), nil
		}
		return
	}
	body := func() io.ReadCloser {
		pr, pw := io.Pipe()
		release := context.AfterFunc(ctx, func() { _ = pw.CloseWithError(context.Cause(ctx)) })
		if a != nil {
			a.bodies.Add(1)
		}
		go func() {
			if a != nil {
				defer a.bodies.Done()
			}
			defer release()
			err := b.fn(untilCut{ctx: ctx, w: pw})
			if cut := context.Cause(ctx); cut != nil {
				err = cut
			}
			_ = pw.CloseWithError(err)
		}()
		return pr
	}
	req.Body = body()
	req.GetBody = func() (io.ReadCloser, error) { return body(), nil }
	req.ContentLength = -1
}

type untilCut struct {
	ctx context.Context
	w   io.Writer
}

func (u untilCut) Write(p []byte) (int, error) {
	if cut := context.Cause(u.ctx); cut != nil {
		return 0, cut
	}
	return u.w.Write(p)
}

func (b *RequestBody) Len() int {
	if b.fn != nil {
		return -1
	}
	return len(b.buffer)
}
