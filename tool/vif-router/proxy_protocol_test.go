package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	link "github.com/lixenwraith/vif/pkg/network"
)

// proxyHeader is what a connection under an edge opens with: the source it names, or the
// peer itself where local, or neither where it is refused.
type proxyHeader struct {
	header []byte
	want   string
	peer   bool
}

// proxyHeaders are the headers an edge writes, and what is none.
func proxyHeaders() map[string]proxyHeader {
	v2 := func(command byte, family byte, block []byte) []byte {
		h := append([]byte(nil), proxyV2Signature[:]...)
		h = append(h, 0x20|command, family<<4|1)
		h = binary.BigEndian.AppendUint16(h, uint16(len(block)))
		return append(h, block...)
	}
	v4 := []byte{203, 0, 113, 9, 10, 0, 0, 1, 0x9c, 0x40, 0x1e, 0x61} // 40000 -> 7777
	v6 := append(append(net.ParseIP("2001:db8::9").To16(), net.ParseIP("fd00::1").To16()...), 0x9c, 0x40, 0x1e, 0x61)
	return map[string]proxyHeader{
		"v1 tcp4":     {[]byte("PROXY TCP4 203.0.113.9 10.0.0.1 40000 7777\r\n"), "203.0.113.9:40000", false},
		"v1 tcp6":     {[]byte("PROXY TCP6 2001:db8::9 fd00::1 40000 7777\r\n"), "[2001:db8::9]:40000", false},
		"v2 tcp4":     {v2(1, 1, v4), "203.0.113.9:40000", false},
		"v2 tcp6":     {v2(1, 2, v6), "[2001:db8::9]:40000", false},
		"v2 local":    {v2(0, 0, nil), "", true},
		"v2 short":    {v2(1, 1, v4[:8]), "", false},
		"v1 nobody":   {[]byte("PROXY TCP4 nobody 10.0.0.1 40000 7777\r\n"), "", false},
		"v1 unknown":  {[]byte("PROXY UNKNOWN\r\n"), "", false},
		"v1 no end":   {[]byte("PROXY TCP4 203.0.113.9 10.0.0.1 40000 7777 and then some more bytes than a line holds, on and on, past the bound of one"), "", false},
		"a vif frame": {[]byte{5, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 16}, "", false},
	}
}

// TestAProxyHeaderNamesTheDialer: the version 1 line nginx writes and the version 2
// header HAProxy writes each yield the source they name, a LOCAL header the peer
// itself, and anything else is refused before a route frame is read.
func TestAProxyHeaderNamesTheDialer(t *testing.T) {
	for name, tt := range proxyHeaders() {
		client, server := net.Pipe()
		go func() {
			_, _ = client.Write(tt.header)
			_, _ = client.Write([]byte("rest"))
		}()
		_ = server.SetReadDeadline(time.Now().Add(time.Second))
		from, err := readProxyHeader(server)
		switch {
		case tt.peer:
			if err != nil || from != server.RemoteAddr() {
				t.Errorf("%s: %v %v, want the peer itself", name, from, err)
			}
		case tt.want == "":
			if err == nil {
				t.Errorf("%s: read %v, want a refusal", name, from)
			}
		case err != nil || from.String() != tt.want:
			t.Errorf("%s: %v %v, want %s", name, from, err, tt.want)
		}
		if err == nil {
			rest := make([]byte, 4)
			if _, err := server.Read(rest); err != nil || string(rest) != "rest" {
				t.Errorf("%s: the header's reader took %q of what followed", name, rest)
			}
		}
		_ = client.Close()
		_ = server.Close()
	}
}

// written is a stream whose bytes are fixed in advance, ended past them, which takes
// whatever is written back.
type written struct {
	net.Conn
	in *bytes.Reader
}

func (c written) Read(p []byte) (int, error)       { return c.in.Read(p) }
func (c written) Write(p []byte) (int, error)      { return len(p), nil }
func (c written) Close() error                     { return nil }
func (c written) SetDeadline(time.Time) error      { return nil }
func (c written) SetWriteDeadline(time.Time) error { return nil }

// FuzzAProxyHeaderIsTakenWholeOrRefused: whatever a connection under an edge opens with
// is one header, taken to its last byte and no further, naming one address a budget is
// keyed on or the peer itself; or it is refused and names nobody, as a header cut short is.
func FuzzAProxyHeaderIsTakenWholeOrRefused(f *testing.F) {
	for _, h := range proxyHeaders() {
		f.Add(append(slices.Clone(h.header), "rest"...))
	}
	peer := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9}
	read := func(input []byte) (src net.Addr, left int, err error) {
		in := bytes.NewReader(input)
		src, err = readProxyHeader(peered{written{in: in}, peer})
		return src, in.Len(), err
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		src, left, err := read(input)
		if err != nil {
			if src != nil {
				t.Fatalf("a header refused (%v) names %v", err, src)
			}
			return
		}
		size := bytes.IndexByte(input, '\n') + 1 // a line's, or what the binary header says
		if bytes.HasPrefix(input, proxyV2Signature[:]) {
			size = len(proxyV2Signature) + 4 + int(binary.BigEndian.Uint16(input[14:]))
		}
		if took := len(input) - left; took != size {
			t.Fatalf("%d bytes were read of a header of %d", took, size)
		}
		if src != net.Addr(peer) && network.AdmissionKey(src) == "" {
			t.Fatalf("a header taken names %v, which no budget is keyed on", src)
		}
		if src, _, err := read(input[:size-1]); err == nil {
			t.Fatalf("a header cut a byte short names %v", src)
		}
	})
}

// askedSessions keeps the names it is asked to route, each unknown.
type askedSessions struct {
	*fakeSessionAllocator
	named []string
}

func (s *askedSessions) routeSession(_ context.Context, id string, _ network.AdmissionKind) (string, error) {
	s.named = append(s.named, id)
	return "", errSessionUnknown
}

// FuzzARouteFrameNamesOneSessionOrNone: whatever a connection opens with, the router
// reads one frame of it and nothing after, and looks a session up, or shows its feed, for
// a route or a watch frame whose whole payload is 16 hex characters, under that name
// alone; for any other it asks about none.
func FuzzARouteFrameNamesOneSessionOrNone(f *testing.F) {
	frame := func(kind link.MessageType, payload string) []byte {
		var b bytes.Buffer
		_ = link.NewMessage(kind, []byte(payload)).Encode(&b)
		return b.Bytes()
	}
	publication := fmt.Sprintf(`{"session":"match","protocol":%d}`, network.ProtocolVersion)
	for _, input := range [][]byte{
		frame(network.MsgSessionRoute, routedID),
		append(frame(network.MsgSessionRoute, routedID), "ping"...),
		frame(network.MsgSessionWatch, routedID),
		frame(network.MsgSessionPublish, publication),
		frame(network.MsgEvent, routedID),
		frame(network.MsgSessionRoute, routedID+"\n"),
		frame(network.MsgSessionRoute, strings.ToUpper(routedID)),
		frame(network.MsgSessionRoute, ""),
		frame(network.MsgSessionRoute, strings.Repeat("0", network.MaxTunnelFrame+1)),
		frame(network.MsgSessionRoute, routedID)[:link.HeaderSize+8],
		proxyHeaders()["v1 tcp4"].header,
	} {
		f.Add(input)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	f.Fuzz(func(t *testing.T, input []byte) {
		sessions := &askedSessions{fakeSessionAllocator: &fakeSessionAllocator{}}
		router := newTCPRouter(sessions, newHolds(1), network.NewAdmissionLimiter(), quiet)
		router.audiences = newAudiences(1, 0)
		in, said := bytes.NewReader(input), 0
		upstream, _, at := router.place(written{in: in}, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9}, func() { said++ })
		if at.watch {
			sessions.named = append(sessions.named, at.id)
		}

		size, want := len(input), []string(nil)
		if len(input) >= link.HeaderSize {
			end := link.HeaderSize + int(binary.BigEndian.Uint16(input[10:]))
			if end > link.HeaderSize+network.MaxTunnelFrame {
				size = link.HeaderSize // too long, refused by its header
			} else if end <= len(input) {
				size = end
				name, kind := string(input[link.HeaderSize:end]), link.MessageType(input[0])
				if (kind == network.MsgSessionRoute || kind == network.MsgSessionWatch) && len(name) == 16 &&
					strings.Trim(name, "0123456789abcdef") == "" {
					want = []string{name}
				}
			}
		}
		if took := len(input) - in.Len(); took != size || said != 1 {
			t.Fatalf("%d bytes were read of a first frame of %d, and the connection spoke %d time(s)", took, size, said)
		}
		if !slices.Equal(sessions.named, want) || upstream != nil {
			t.Fatalf("a first frame of kind %#x asked for %q, want %q", input[0], sessions.named, want)
		}
	})
}
