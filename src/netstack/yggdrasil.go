package netstack

import (
	"log"
	"net"
	"sync"

	"github.com/yggdrasil-network/yggdrasil-go/src/core"
	"github.com/yggdrasil-network/yggdrasil-go/src/ipv6rwc"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
)

type YggdrasilNIC struct {
	ipv6rwc     *ipv6rwc.ReadWriteCloser
	dispatcher  stack.NetworkDispatcher
	readBuf     []byte
	rstPackets  chan *stack.PacketBuffer
	packetQueue chan *buffer.View
	done        chan struct{}
	closeOnce   sync.Once
	loops       sync.WaitGroup
}

func (s *YggdrasilNetstack) NewYggdrasilNIC(ygg *core.Core) tcpip.Error {
	rwc := ipv6rwc.NewReadWriteCloser(ygg)
	// ipv6rwc starts at 1280 and leaves raising it to the caller, as the TUN adapter does.
	rwc.SetMTU(rwc.MaxMTU())
	mtu := rwc.MTU()
	nic := &YggdrasilNIC{
		ipv6rwc:     rwc,
		readBuf:     make([]byte, mtu),
		rstPackets:  make(chan *stack.PacketBuffer, 100),
		packetQueue: make(chan *buffer.View, 1000),
		done:        make(chan struct{}),
	}
	s.nic = nic
	if err := s.stack.CreateNIC(1, nic); err != nil {
		return err
	}
	go func() {
		var rx int
		var err error
		for {
			rx, err = nic.ipv6rwc.Read(nic.readBuf)
			if err != nil {
				return
			}
			if !nic.queuePacket(nic.readBuf[:rx]) {
				return
			}
		}
	}()
	nic.loops.Add(2)
	go func() {
		defer nic.loops.Done()
		for {
			select {
			case packet := <-nic.packetQueue:
				pkb := stack.NewPacketBuffer(stack.PacketBufferOptions{
					Payload: buffer.MakeWithView(packet),
				})
				nic.dispatcher.DeliverNetworkPacket(ipv6.ProtocolNumber, pkb)
				pkb.DecRef()
			case <-nic.done:
				return
			}
		}
	}()
	go func() {
		defer nic.loops.Done()
		for {
			select {
			case pkt := <-nic.rstPackets:
				if pkt == nil {
					continue
				}
				_ = nic.writePacket(pkt)
				pkt.DecRef()
			case <-nic.done:
				return
			}
		}
	}()
	_, snet, err := net.ParseCIDR("0200::/7")
	if err != nil {
		return &tcpip.ErrBadAddress{}
	}
	subnet, err := tcpip.NewSubnet(
		tcpip.AddrFromSlice(snet.IP.To16()),
		tcpip.MaskFrom(string(snet.Mask)),
	)
	if err != nil {
		return &tcpip.ErrBadAddress{}
	}
	s.stack.AddRoute(tcpip.Route{
		Destination: subnet,
		NIC:         1,
	})
	if s.stack.HandleLocal() {
		ip := ygg.Address()
		if err := s.stack.AddProtocolAddress(
			1,
			tcpip.ProtocolAddress{
				Protocol:          ipv6.ProtocolNumber,
				AddressWithPrefix: tcpip.AddrFromSlice(ip.To16()).WithPrefix(),
			},
			stack.AddressProperties{},
		); err != nil {
			return err
		}
	}
	return nil
}

// queuePacket hands a copy of a received packet to the delivery loop. It
// reports false once the NIC is closed.
func (e *YggdrasilNIC) queuePacket(b []byte) bool {
	packet := buffer.NewViewWithData(b)
	select {
	case e.packetQueue <- packet:
		return true
	case <-e.done:
		packet.Release()
		return false
	default:
		packet.Release()
		log.Println("Packet queue full, dropping packet")
		return true
	}
}

func (e *YggdrasilNIC) Attach(dispatcher stack.NetworkDispatcher) { e.dispatcher = dispatcher }

func (e *YggdrasilNIC) IsAttached() bool { return e.dispatcher != nil }

func (e *YggdrasilNIC) MTU() uint32 { return uint32(e.ipv6rwc.MTU()) }

func (e *YggdrasilNIC) SetMTU(uint32) {}

func (*YggdrasilNIC) Capabilities() stack.LinkEndpointCapabilities { return stack.CapabilityNone }

func (*YggdrasilNIC) MaxHeaderLength() uint16 { return 40 }

func (*YggdrasilNIC) LinkAddress() tcpip.LinkAddress { return "" }

func (*YggdrasilNIC) SetLinkAddress(tcpip.LinkAddress) {}

func (*YggdrasilNIC) Wait() {}

func (e *YggdrasilNIC) writePacket(
	pkt *stack.PacketBuffer,
) tcpip.Error {
	// We need to recover from panic() here because
	// parser in ToView() gets confused on some packets
	// without payload and panics
	defer func() {
		r := recover()
		if r != nil {
		}
	}()
	// The view belongs to this call alone, and every connection writes from
	// a goroutine of its own. Write copies the packet before it returns.
	vv := pkt.ToView()
	defer vv.Release()
	if _, err := e.ipv6rwc.Write(vv.AsSlice()); err != nil {
		return &tcpip.ErrAborted{}
	}
	return nil
}

func (e *YggdrasilNIC) WritePackets(
	list stack.PacketBufferList,
) (int, tcpip.Error) {
	var i int = 0
	var err tcpip.Error = nil
	for i, pkt := range list.AsSlice() {
		if pkt.Data().Size() == 0 {
			if pkt.Network().TransportProtocol() == tcp.ProtocolNumber {
				tcpHeader := header.TCP(pkt.TransportHeader().Slice())
				if (tcpHeader.Flags() & header.TCPFlagRst) == header.TCPFlagRst {
					pkt.IncRef()
					select {
					case e.rstPackets <- pkt:
						// Packet queued successfully
					default:
						// Channel full, drop packet and release ref
						pkt.DecRef()
					}
					continue
				}
			}
		}
		err = e.writePacket(pkt)
		if err != nil {
			log.Println(err)
			return i - 1, err
		}
	}

	return i, nil
}

func (e *YggdrasilNIC) WriteRawPacket(*stack.PacketBuffer) tcpip.Error {
	panic("not implemented")
}

func (*YggdrasilNIC) ARPHardwareType() header.ARPHardwareType {
	return header.ARPHardwareNone
}

func (e *YggdrasilNIC) AddHeader(*stack.PacketBuffer) {
}

func (e *YggdrasilNIC) ParseHeader(*stack.PacketBuffer) bool {
	return true
}

// Close stops the goroutines that move packets and waits for them. The one
// reading from Yggdrasil stops once the core is closed.
func (e *YggdrasilNIC) Close() {
	e.closeOnce.Do(func() { close(e.done) })
	e.loops.Wait()
}

func (e *YggdrasilNIC) SetOnCloseAction(func()) {}
