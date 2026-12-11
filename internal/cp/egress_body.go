package cp

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
)

// maxMemoryBody is the largest request body held in memory for repeating;
// a larger one is spilled to a temporary file.
const maxMemoryBody = 1 << 20

// repeatableBody makes req.Body repeatable through req.GetBody, in memory up
// to maxMemoryBody and in a temporary file above it, and keeps
// req.ContentLength. The returned cleanup removes the file; it is safe to
// call more than once.
func repeatableBody(req *http.Request) (cleanup func(), err error) {
	noop := func() {}
	if req.Body == nil || req.Body == http.NoBody {
		return noop, nil
	}
	src := req.Body
	defer func() { _ = src.Close() }()

	head, err := io.ReadAll(io.LimitReader(src, maxMemoryBody+1))
	if err != nil {
		return noop, fmt.Errorf("read request body: %w", err)
	}
	if len(head) <= maxMemoryBody {
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(head)), nil }
		req.Body, _ = req.GetBody()
		return noop, nil
	}

	f, err := os.CreateTemp("", "orc-egress-body-*")
	if err != nil {
		return noop, fmt.Errorf("spill request body: %w", err)
	}
	var once sync.Once
	cleanup = func() {
		once.Do(func() {
			_ = f.Close()
			_ = os.Remove(f.Name())
		})
	}
	if _, err := f.Write(head); err != nil {
		cleanup()
		return noop, fmt.Errorf("spill request body: %w", err)
	}
	if _, err := io.Copy(f, src); err != nil {
		cleanup()
		return noop, fmt.Errorf("spill request body: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		cleanup()
		return noop, fmt.Errorf("spill request body: %w", err)
	}
	size := st.Size()
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(f, 0, size)), nil
	}
	req.Body, _ = req.GetBody()
	return cleanup, nil
}

// cleanupBody calls cleanup when the response body is closed.
type cleanupBody struct {
	io.ReadCloser
	cleanup func()
}

func (b cleanupBody) Close() error {
	err := b.ReadCloser.Close()
	b.cleanup()
	if err != nil {
		return fmt.Errorf("close response body: %w", err)
	}
	return nil
}
