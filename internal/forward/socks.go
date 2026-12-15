package forward

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	sshtransport "github.com/Hello-CTF/NexTerm/internal/transport/ssh"
	gossh "golang.org/x/crypto/ssh"
)

const (
	socksVersion            = 5
	socksNoAuth             = 0
	socksNoAcceptable       = 0xff
	socksConnect            = 1
	socksSucceeded          = 0
	socksGeneralFailure     = 1
	socksNotAllowed         = 2
	socksNetworkUnreachable = 3
	socksHostUnreachable    = 4
	socksConnectionRefused  = 5
	socksCommandUnsupported = 7
	socksAddressUnsupported = 8
)

var errSOCKSVersion = errors.New("unsupported SOCKS version")

func (s *Service) serveSOCKS(f *forwarder, client net.Conn) error {
	deadline := time.Now().Add(s.handshakeTimeout)
	if err := client.SetDeadline(deadline); err != nil {
		return err
	}
	if err := negotiateSOCKS(client); err != nil {
		return err
	}
	target, command, err := readSOCKSRequest(client)
	if err != nil {
		_ = writeSOCKSReply(client, socksAddressUnsupported)
		return err
	}
	if command != socksConnect {
		_ = writeSOCKSReply(client, socksCommandUnsupported)
		return msg.Errorf("SOCKS command %d is not supported", command)
	}
	// The upstream dial ends before the client deadline so the failure reply
	// still reaches the client instead of a reset.
	dialCtx, cancel := context.WithDeadline(f.ctx, deadline.Add(-socksReplyReserve(s.handshakeTimeout)))
	upstream, err := s.openUpstream(dialCtx, f.sessionID, target)
	cancel()
	if err != nil {
		_ = writeSOCKSReply(client, socksReplyForError(err))
		return err
	}
	if err := writeSOCKSReply(client, socksSucceeded); err != nil {
		_ = upstream.Close()
		return err
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		_ = upstream.Close()
		return err
	}
	return f.relayTracked(client, upstream)
}

func negotiateSOCKS(conn net.Conn) error {
	var header [2]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return err
	}
	if header[0] != socksVersion {
		return errSOCKSVersion
	}
	if header[1] == 0 {
		_ = writeAll(conn, []byte{socksVersion, socksNoAcceptable})
		return msg.New("The SOCKS client did not provide an authentication method")
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	for _, method := range methods {
		if method == socksNoAuth {
			return writeAll(conn, []byte{socksVersion, socksNoAuth})
		}
	}
	if err := writeAll(conn, []byte{socksVersion, socksNoAcceptable}); err != nil {
		return err
	}
	return msg.New("The SOCKS client does not support no-authentication mode")
}

func readSOCKSRequest(conn net.Conn) (string, byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return "", 0, err
	}
	if header[0] != socksVersion {
		return "", 0, errSOCKSVersion
	}
	if header[2] != 0 {
		return "", 0, msg.New("SOCKS RSV must be 0")
	}
	var host string
	switch header[3] {
	case 1:
		var address [4]byte
		if _, err := io.ReadFull(conn, address[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(address[:]).String()
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return "", 0, err
		}
		if length[0] == 0 {
			return "", 0, msg.New("The SOCKS domain name is empty")
		}
		address := make([]byte, int(length[0]))
		if _, err := io.ReadFull(conn, address); err != nil {
			return "", 0, err
		}
		if !utf8.Valid(address) {
			return "", 0, msg.New("The SOCKS domain name is not valid UTF-8")
		}
		host = string(address)
	case 4:
		var address [16]byte
		if _, err := io.ReadFull(conn, address[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(address[:]).String()
	default:
		return "", 0, msg.Errorf("SOCKS address type %d is not supported", header[3])
	}
	var port [2]byte
	if _, err := io.ReadFull(conn, port[:]); err != nil {
		return "", 0, err
	}
	value := binary.BigEndian.Uint16(port[:])
	if value == 0 {
		return "", 0, msg.New("The SOCKS destination port is 0")
	}
	return net.JoinHostPort(host, strconv.Itoa(int(value))), header[1], nil
}

func socksReplyReserve(handshakeTimeout time.Duration) time.Duration {
	return min(time.Second, handshakeTimeout/4)
}

// socksReplyForError maps an upstream dial failure to a SOCKS5 reply code.
func socksReplyForError(err error) byte {
	var openErr *gossh.OpenChannelError
	if errors.As(err, &openErr) {
		if openErr.Reason == gossh.Prohibited {
			return socksNotAllowed
		}
		switch sshtransport.ClassifyChannelOpenMessage(openErr.Message) {
		case sshtransport.ErrorKindRefused:
			return socksConnectionRefused
		case sshtransport.ErrorKindUnreachable:
			if strings.Contains(strings.ToLower(openErr.Message), "network is unreachable") {
				return socksNetworkUnreachable
			}
			return socksHostUnreachable
		case sshtransport.ErrorKindTimeout, sshtransport.ErrorKindDNS:
			return socksHostUnreachable
		}
		return socksGeneralFailure
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return socksHostUnreachable
	}
	return socksGeneralFailure
}

func writeSOCKSReply(conn net.Conn, reply byte) error {
	return writeAll(conn, []byte{socksVersion, reply, 0, 1, 0, 0, 0, 0, 0, 0})
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := writer.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
