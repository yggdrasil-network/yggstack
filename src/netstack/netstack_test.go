package netstack

import (
	"bytes"
	"io"
	"net"
	"net/url"
	"runtime"
	"testing"
	"time"

	"github.com/yggdrasil-network/yggdrasil-go/src/config"
	"github.com/yggdrasil-network/yggdrasil-go/src/core"

	"gvisor.dev/gvisor/pkg/buffer"
)

func newNode(tb testing.TB) *core.Core {
	tb.Helper()
	cfg := config.GenerateConfig()
	if err := cfg.GenerateSelfSignedCertificate(); err != nil {
		tb.Fatal(err)
	}
	c, err := core.New(cfg.Certificate, nil)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(c.Stop)
	return c
}

// connectedStacks peers two nodes over TCP and puts a netstack on each.
func connectedStacks(tb testing.TB) (a, b *YggdrasilNetstack, coreA *core.Core) {
	tb.Helper()
	coreA, coreB := newNode(tb), newNode(tb)
	listenURL, _ := url.Parse("tcp://localhost:0")
	l, err := coreA.Listen(listenURL, "")
	if err != nil {
		tb.Fatal(err)
	}
	peerURL, _ := url.Parse("tcp://" + l.Addr().String())
	if err := coreB.CallPeer(peerURL, ""); err != nil {
		tb.Fatal(err)
	}
	if a, err = CreateYggdrasilNetstack(coreA); err != nil {
		tb.Fatal(err)
	}
	if b, err = CreateYggdrasilNetstack(coreB); err != nil {
		tb.Fatal(err)
	}
	return a, b, coreA
}

// dial connects to addr, trying again while the path between the nodes
// forms.
func dial(b *YggdrasilNetstack, addr *net.TCPAddr) (net.Conn, error) {
	deadline := time.Now().Add(20 * time.Second)
	for {
		conn, err := b.DialTCP(addr)
		if err == nil || time.Now().After(deadline) {
			return conn, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Run with -race: every TCP connection writes its packets from a goroutine of
// its own.
func TestConcurrentStreamsArriveWhole(t *testing.T) {
	a, b, coreA := connectedStacks(t)
	addr := &net.TCPAddr{IP: coreA.Address(), Port: 80}
	l, err := a.ListenTCP(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	const streams, size = 4, 1 << 20
	got := make(chan bool, streams)
	go func() {
		for range streams {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, size)
				_, err := io.ReadFull(conn, buf)
				got <- err == nil && bytes.Equal(buf, bytes.Repeat([]byte{buf[0]}, size))
			}()
		}
	}()
	for i := range streams {
		go func() {
			conn, err := dial(b, addr)
			if err != nil {
				got <- false
				return
			}
			defer conn.Close()
			_, _ = conn.Write(bytes.Repeat([]byte{byte(i + 1)}, size))
		}()
	}
	for range streams {
		select {
		case ok := <-got:
			if !ok {
				t.Fatal("a stream arrived damaged")
			}
		case <-time.After(60 * time.Second):
			t.Fatal("the streams did not arrive")
		}
	}
}

func TestCloseStopsTheStackGoroutines(t *testing.T) {
	c := newNode(t)
	before := runtime.NumGoroutine()
	s, err := CreateYggdrasilNetstack(c)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	c.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			t.Fatalf("%d goroutines left over:\n%s", runtime.NumGoroutine()-before, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Packets arrive at line rate, so handing one to the delivery loop should
// reuse pooled buffers rather than allocate.
func TestQueuePacketDoesNotAllocate(t *testing.T) {
	nic := &YggdrasilNIC{packetQueue: make(chan *buffer.View, 1), done: make(chan struct{})}
	packet := make([]byte, 1400)
	allocs := testing.AllocsPerRun(100, func() {
		nic.queuePacket(packet)
		(<-nic.packetQueue).Release()
	})
	if allocs != 0 {
		t.Fatalf("queuePacket allocated %v times per packet, want 0", allocs)
	}
}
