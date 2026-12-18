package netgear

import (
	"bufio"
	"net"

	"github.com/scrapli/scrapligo/transport"
)

const (
	telnetSE   = 240
	telnetSB   = 250
	telnetWILL = 251
	telnetWONT = 252
	telnetDO   = 253
	telnetDONT = 254
	telnetIAC  = 255

	telnetEcho = 1
	telnetSGA  = 3
)

// windowsTelnet supplies an already connected, cancellable TCP stream to
// Scrapligo v1. It consumes Telnet negotiations before handing off CLI bytes.
type windowsTelnet struct {
	net.Conn
	reader *bufio.Reader
}

func (*windowsTelnet) Open(*transport.Args) error { return nil }
func (*windowsTelnet) IsAlive() bool              { return true }
func (t *windowsTelnet) Write(data []byte) error {
	_, err := t.Conn.Write(data)
	return err
}

func (t *windowsTelnet) Read(size int) ([]byte, error) {
	data := make([]byte, 0, size)
	for len(data) < size && (len(data) == 0 || t.reader.Buffered() > 0) {
		value, err := t.reader.ReadByte()
		if err != nil {
			return nil, err
		}
		if value == telnetIAC {
			command, err := t.reader.ReadByte()
			if err != nil {
				return nil, err
			}
			if command != telnetIAC {
				if err := t.negotiate(command); err != nil {
					return nil, err
				}
				continue
			}
		}
		data = append(data, value)
	}
	return data, nil
}

func (t *windowsTelnet) negotiate(command byte) error {
	switch command {
	case telnetWILL, telnetWONT, telnetDO, telnetDONT:
		option, err := t.reader.ReadByte()
		if err != nil {
			return err
		}
		switch command {
		case telnetWILL:
			reply := byte(telnetDONT)
			if option == telnetEcho || option == telnetSGA {
				reply = telnetDO
			}
			return t.Write([]byte{telnetIAC, reply, option})
		case telnetDO:
			reply := byte(telnetWONT)
			if option == telnetSGA {
				reply = telnetWILL
			}
			return t.Write([]byte{telnetIAC, reply, option})
		}
	case telnetSB:
		// The supported options have no subnegotiation. Discard the payload,
		// accounting for escaped IAC bytes, without buffering it.
		for {
			value, err := t.reader.ReadByte()
			if err != nil {
				return err
			}
			if value == telnetIAC {
				next, err := t.reader.ReadByte()
				if err != nil {
					return err
				}
				if next == telnetSE {
					return nil
				}
			}
		}
	}
	return nil
}
