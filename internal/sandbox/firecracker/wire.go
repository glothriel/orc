// Package firecracker is the sandbox driver on Firecracker microVMs: a
// VM per sandbox, booted from a root filesystem with dockerd, wrapped in
// a container of its own (its network namespace, /dev/kvm), and reached
// over vsock only. Inside, orc-sandboxd (ServeSandboxd) forwards each gateway's
// 127.0.0.1 port to the host over vsock and runs the host's commands.
package firecracker

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// The exec protocol on a vsock stream: the host sends one JSON line
// (execRequest), then frames both ways until the sandbox sends frameExit.
// Closing the stream from the host kills the command.
const (
	// execPort is the sandbox's vsock port for commands.
	execPort = 1000
	// hostCID is the vsock address of the host as seen by the sandbox.
	hostCID = 2
	// firstGatewayPort is the sandbox TCP port (and host vsock port) of the
	// first gateway; the next ones follow.
	firstGatewayPort = 10001
	// maxFrame bounds one frame's payload.
	maxFrame = 1 << 20
)

const (
	frameStdin    byte = 1 // host to sandbox
	frameStdinEOF byte = 2 // host to sandbox, empty
	frameStdout   byte = 3 // sandbox to host
	frameStderr   byte = 4 // sandbox to host
	frameExit     byte = 5 // sandbox to host: the exit code as 4 bytes, big endian
)

// execRequest starts a command in the sandbox.
type execRequest struct {
	Args []string          `json:"args"`
	Env  map[string]string `json:"env,omitempty"`
	Dir  string            `json:"dir,omitempty"`
}

func writeFrame(w io.Writer, typ byte, p []byte) error {
	var h [5]byte
	h[0] = typ
	binary.BigEndian.PutUint32(h[1:], uint32(len(p))) //nolint:gosec // frames are below maxFrame
	if _, err := w.Write(h[:]); err != nil {
		return fmt.Errorf("frame: %w", err)
	}
	if len(p) > 0 {
		if _, err := w.Write(p); err != nil {
			return fmt.Errorf("frame: %w", err)
		}
	}
	return nil
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err //nolint:wrapcheck // io.EOF is the end of the stream
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, fmt.Errorf("frame: %w", err)
	}
	return h[0], p, nil
}

// bootParams are the kernel command line parameters the driver passes to
// orc-sandboxd: the gateway ports to forward, and the time.
const (
	paramForward = "orc.forward"
	paramNow     = "orc.now"
	// paramImage is the name of the sandbox's image; the boot init clears the
	// overlay's upper layer when it differs from the one it recorded.
	paramImage = "orc.image"
	// paramDaemonToken is the daemon token of the sandbox, which stage2 gives
	// dockerd in HTTPS_PROXY.
	paramDaemonToken = "orc.daemon-token"
	// paramCaches lists the cache disks, one per drive after vdb in this
	// order: <name>=<absolute path, or - for none>,...
	paramCaches = "orc.caches"
)

// parseForward reads the ports of orc.forward=10001,10002 from a kernel
// command line.
func parseForward(cmdline string) ([]uint32, error) {
	for _, f := range strings.Fields(cmdline) {
		v, ok := strings.CutPrefix(f, paramForward+"=")
		if !ok {
			continue
		}
		var ports []uint32
		for _, s := range strings.Split(v, ",") {
			if s == "" {
				continue
			}
			p, err := strconv.ParseUint(s, 10, 16)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", paramForward, err)
			}
			ports = append(ports, uint32(p))
		}
		return ports, nil
	}
	return nil, nil
}

// errNoExit is a stream that ended before the sandbox sent the exit code.
var errNoExit = errors.New("the sandbox closed the command stream without an exit code")
