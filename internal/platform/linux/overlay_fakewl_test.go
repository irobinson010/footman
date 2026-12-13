//go:build linux

package linux

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

// fakeShell is a tiny Wayland server with wl_compositor, wl_shm and
// zwlr_layer_shell_v1, for testing the overlay helper without a desktop. It
// records what the client asked for: the layer, the anchor, the margins, the
// input region and the pixels of the buffer attached.
type fakeShell struct {
	t      *testing.T
	socket string

	mu     sync.Mutex
	ifaces map[uint32]string
	conn   *net.UnixConn
	wmu    sync.Mutex

	// What the client did.
	noLayerShell  bool
	layerID       uint32
	surfaceID     uint32
	surfaceOf     map[uint32]uint32 // layer id -> surface id
	layer         uint32
	namespace     string
	size          [2]uint32
	anchor        uint32
	exclusive     int32
	margin        [4]int32
	keyboard      uint32
	inputRegion   uint32
	regionAdds    map[uint32]int
	configured    bool
	acked         bool
	attached      bool
	committedAt   []string // "bare" or "buffer", per commit
	bufW, bufH    int32
	bufStride     int32
	bufFormat     uint32
	pixels        []byte
	poolOf        map[uint32][]byte
	destroyed     map[string]int
	regionAtFirst uint32 // the input region at the first commit
}

func newFakeShell(t *testing.T, noLayerShell bool) *fakeShell {
	t.Helper()
	dir, err := os.MkdirTemp("", "fmls")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeShell{t: t, socket: filepath.Join(dir, "wl"), noLayerShell: noLayerShell, surfaceOf: map[uint32]uint32{},
		regionAdds: map[uint32]int{}, poolOf: map[uint32][]byte{}, destroyed: map[string]int{}}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: f.socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conn = c
			f.ifaces = map[uint32]string{1: "wl_display"}
			f.mu.Unlock()
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeShell) send(obj uint32, op uint16, args ...[]byte) {
	size := 8
	for _, a := range args {
		size += len(a)
	}
	msg := make([]byte, 8, size)
	binary.LittleEndian.PutUint32(msg, obj)
	binary.LittleEndian.PutUint32(msg[4:], uint32(size)<<16|uint32(op))
	for _, a := range args {
		msg = append(msg, a...)
	}
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	f.wmu.Lock()
	defer f.wmu.Unlock()
	_, _ = c.Write(msg)
}

func (f *fakeShell) serve(c *net.UnixConn) {
	var buf []byte
	var fds []int
	chunk := make([]byte, 4096)
	oob := make([]byte, 256)
	for {
		n, oobn, _, _, err := c.ReadMsgUnix(chunk, oob)
		if oobn > 0 {
			msgs, _ := syscall.ParseSocketControlMessage(oob[:oobn])
			for _, m := range msgs {
				got, _ := syscall.ParseUnixRights(&m)
				fds = append(fds, got...)
			}
		}
		if n > 0 {
			// On an error (the client hung up) n can be -1.
			buf = append(buf, chunk[:n]...)
		}
		for len(buf) >= 8 {
			obj := binary.LittleEndian.Uint32(buf)
			so := binary.LittleEndian.Uint32(buf[4:])
			size, op := int(so>>16), uint16(so&0xffff)
			if len(buf) < size {
				break
			}
			body := buf[8:size]
			buf = buf[size:]
			f.request(obj, op, body, func() int { fd := fds[0]; fds = fds[1:]; return fd })
		}
		if err != nil {
			return
		}
	}
}

func (f *fakeShell) request(obj uint32, op uint16, body []byte, takeFD func() int) {
	r := wlReader{b: body}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.ifaces[obj] {
	case "wl_display":
		switch op {
		case 0: // sync
			cb := r.uint()
			f.mu.Unlock()
			f.send(cb, 0, wlUint(0))
			f.send(1, 1, wlUint(cb))
			f.mu.Lock()
		case 1: // get_registry
			reg := r.uint()
			f.ifaces[reg] = "wl_registry"
			f.mu.Unlock()
			f.send(reg, 0, wlUint(1), wlString("wl_compositor"), wlUint(4))
			f.send(reg, 0, wlUint(2), wlString("wl_shm"), wlUint(1))
			if !f.noLayerShell {
				f.send(reg, 0, wlUint(3), wlString("zwlr_layer_shell_v1"), wlUint(4))
			}
			f.mu.Lock()
		}
	case "wl_registry":
		r.uint()
		name := r.str()
		r.uint()
		f.ifaces[r.uint()] = name
	case "wl_compositor":
		id := r.uint()
		switch op {
		case 0:
			f.ifaces[id] = "wl_surface"
			f.surfaceID = id
		case 1:
			f.ifaces[id] = "wl_region"
		}
	case "wl_region":
		if op == 1 {
			f.regionAdds[obj]++
		}
	case "wl_surface":
		switch op {
		case 0:
			f.destroyed["surface"]++
		case 1: // attach
			f.attached = r.uint() != 0
		case 5:
			f.inputRegion = r.uint()
		case 6: // commit
			kind := "bare"
			if f.attached {
				kind = "buffer"
			}
			f.committedAt = append(f.committedAt, kind)
			if f.regionAtFirst == 0 {
				f.regionAtFirst = f.inputRegion
			}
			if layer := f.layerID; layer != 0 && !f.configured {
				f.configured = true
				w, h := f.size[0], f.size[1]
				f.mu.Unlock()
				f.send(layer, 0, wlUint(42), wlUint(w), wlUint(h))
				f.mu.Lock()
			}
		}
	case "zwlr_layer_shell_v1":
		if op == 0 {
			id := r.uint()
			surf := r.uint()
			r.uint() // output
			f.layer = r.uint()
			f.namespace = r.str()
			f.ifaces[id] = "zwlr_layer_surface_v1"
			f.layerID = id
			f.configured, f.attached = false, false
			f.surfaceOf[id] = surf
		}
	case "zwlr_layer_surface_v1":
		switch op {
		case 0:
			f.size = [2]uint32{r.uint(), r.uint()}
		case 1:
			f.anchor = r.uint()
		case 2:
			f.exclusive = int32(r.uint())
		case 3:
			for i := range f.margin {
				f.margin[i] = int32(r.uint())
			}
		case 4:
			f.keyboard = r.uint()
		case 6:
			f.acked = r.uint() == 42
		case 7:
			f.destroyed["layer"]++
		}
	case "wl_shm":
		if op == 0 {
			id := r.uint()
			fd := takeFD()
			size := int(r.uint())
			f.ifaces[id] = "wl_shm_pool"
			data := make([]byte, size)
			file := os.NewFile(uintptr(fd), "pool")
			_, _ = file.ReadAt(data, 0)
			_ = file.Close()
			f.poolOf[id] = data
		}
	case "wl_shm_pool":
		if op == 0 {
			id := r.uint()
			off := int(r.uint())
			f.bufW, f.bufH, f.bufStride = int32(r.uint()), int32(r.uint()), int32(r.uint())
			f.bufFormat = r.uint()
			f.ifaces[id] = "wl_buffer"
			f.pixels = f.poolOf[obj][off:]
		}
	case "wl_buffer":
		if op == 0 {
			f.destroyed["buffer"]++
		}
	}
}

var _ = io.EOF
