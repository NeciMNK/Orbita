package netproxy

// This file implements the client side of SOCKS5 (RFC 1928, CONNECT only) with user name and
// password authentication (RFC 1929).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"time"
)

const (
	socksVersion     = 0x05
	socksAuthVersion = 0x01 // version of the RFC 1929 sub-negotiation

	methodNone         = 0x00
	methodPassword     = 0x02
	methodUnacceptable = 0xff

	commandConnect = 0x01

	addressIPv4   = 0x01
	addressDomain = 0x03
	addressIPv6   = 0x04

	// handshakeTimeout bounds the negotiation, so that a proxy that accepts connections but
	// never answers cannot block a request for good.
	handshakeTimeout = 20 * time.Second
)

// socksReplies are the failures of RFC 1928, section 6.
var socksReplies = map[byte]string{
	1: "general failure", 2: "connection not allowed", 3: "network unreachable", 4: "host unreachable",
	5: "connection refused", 6: "TTL expired", 7: "command not supported", 8: "address type not supported",
}

// dialSOCKS connects to addr (host:port) through a SOCKS5 proxy. With socks5h the proxy
// resolves host names, with socks5 this machine does.
func dialSOCKS(ctx context.Context, dialer *net.Dialer, proxy *url.URL, addr string) (net.Conn, error) {
	request, err := connectRequest(ctx, proxy.Scheme == "socks5", addr)
	if err != nil {
		return nil, fmt.Errorf("socks5: %w", err)
	}
	conn, err := dialer.DialContext(ctx, "tcp", hostPort(proxy))
	if err != nil {
		return nil, fmt.Errorf("socks5: connect to the proxy: %w", err)
	}
	// A canceled request must not wait for the proxy: a deadline in the past ends any
	// pending read or write.
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	err = handshake(conn, proxy.User, request)
	if !stop() && err == nil {
		// The deadline of the canceled context is or will be set, so conn is unusable.
		err = ctx.Err()
	}
	if err == nil {
		err = conn.SetDeadline(time.Time{}) // from here on, the HTTP client sets the limits
	}
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("socks5: %w", err)
	}
	return conn, nil
}

// connectRequest encodes the CONNECT request for addr.
func connectRequest(ctx context.Context, resolveLocally bool, addr string) ([]byte, error) {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, errors.New("invalid destination port")
	}
	ip, err := netip.ParseAddr(host)
	if err != nil && resolveLocally {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, errors.New("the destination has no address")
		}
		ip = ips[0]
		// Many proxies have no IPv6 connectivity, so prefer IPv4.
		for _, candidate := range ips {
			if candidate.Unmap().Is4() {
				ip = candidate
				break
			}
		}
	}
	request := []byte{socksVersion, commandConnect, 0}
	ip = ip.Unmap()
	switch {
	case ip.Is4():
		request = append(append(request, addressIPv4), ip.AsSlice()...)
	case ip.Is6():
		request = append(append(request, addressIPv6), ip.AsSlice()...)
	case len(host) == 0 || len(host) > 255: // the length is encoded in one byte
		return nil, errors.New("invalid destination host")
	default:
		request = append(append(request, addressDomain, byte(len(host))), host...)
	}
	return append(request, byte(port>>8), byte(port)), nil
}

// handshake negotiates the authentication, sends the request and reads the reply. It reads
// exactly the bytes of the negotiation: everything after them belongs to the destination.
func handshake(conn io.ReadWriter, user *url.Userinfo, request []byte) error {
	methods := []byte{methodNone}
	if user != nil {
		methods = append(methods, methodPassword)
	}
	if _, err := conn.Write(append([]byte{socksVersion, byte(len(methods))}, methods...)); err != nil {
		return err
	}
	var choice [2]byte
	if _, err := io.ReadFull(conn, choice[:]); err != nil {
		return fmt.Errorf("read the authentication method: %w", err)
	}
	if choice[0] != socksVersion {
		return errors.New("the server does not speak SOCKS5")
	}
	switch {
	case choice[1] == methodNone:
	case choice[1] == methodPassword && user != nil:
		if err := authenticate(conn, user); err != nil {
			return err
		}
	case choice[1] == methodUnacceptable:
		return errors.New("the proxy accepts none of the authentication methods")
	default:
		return errors.New("the proxy chose an authentication method that was not offered")
	}

	if _, err := conn.Write(request); err != nil {
		return err
	}
	var reply [4]byte // version, result, reserved, type of the bound address
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return fmt.Errorf("read the reply: %w", err)
	}
	if reply[0] != socksVersion {
		return errors.New("malformed reply")
	}
	if reply[1] != 0 {
		text := socksReplies[reply[1]]
		if text == "" {
			text = "unknown failure"
		}
		return fmt.Errorf("the proxy refused the connection: %s (code %d)", text, reply[1])
	}
	// The bound address is of no use, but must be consumed.
	length := 0
	switch reply[3] {
	case addressIPv4:
		length = net.IPv4len
	case addressIPv6:
		length = net.IPv6len
	case addressDomain:
		var size [1]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return fmt.Errorf("read the reply: %w", err)
		}
		length = int(size[0])
	default:
		return errors.New("malformed reply")
	}
	if _, err := io.CopyN(io.Discard, conn, int64(length)+2); err != nil { // address and port
		return fmt.Errorf("read the reply: %w", err)
	}
	return nil
}

// authenticate performs the RFC 1929 sub-negotiation. parseURL has checked the lengths.
func authenticate(conn io.ReadWriter, user *url.Userinfo) error {
	name := user.Username()
	password, _ := user.Password()
	message := append([]byte{socksAuthVersion, byte(len(name))}, name...)
	message = append(append(message, byte(len(password))), password...)
	if _, err := conn.Write(message); err != nil {
		return err
	}
	var status [2]byte
	if _, err := io.ReadFull(conn, status[:]); err != nil {
		return fmt.Errorf("read the authentication result: %w", err)
	}
	if status[1] != 0 {
		return errors.New("the proxy refused the user name or password")
	}
	return nil
}
