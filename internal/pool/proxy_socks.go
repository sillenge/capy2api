package pool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"time"
)

// socks5DialContext establishes an RFC 1928 CONNECT tunnel and forwards DNS
// names to the SOCKS server, avoiding local DNS leaks for upstream destinations.
func socks5DialContext(ctx context.Context, network string, proxyURL *url.URL, target string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, errors.New("SOCKS5 supports TCP only")
	}
	dialer := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", proxyURL.Host)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	ok := false
	defer func() {
		stop()
		if !ok {
			_ = conn.Close()
		}
	}()
	if deadline, has := ctx.Deadline(); has {
		_ = conn.SetDeadline(deadline)
	}
	methods := []byte{0}
	if proxyURL.User != nil {
		methods = []byte{2}
	}
	greeting := []byte{5, byte(len(methods))}
	greeting = append(greeting, methods...)
	if _, err = conn.Write(greeting); err != nil {
		return nil, err
	}
	selection := make([]byte, 2)
	if _, err = io.ReadFull(conn, selection); err != nil {
		return nil, err
	}
	if selection[0] != 5 || selection[1] == 0xff || (selection[1] == 2 && proxyURL.User == nil) {
		return nil, errors.New("SOCKS5 proxy rejected authentication method")
	}
	if selection[1] == 2 {
		user := proxyURL.User.Username()
		password, _ := proxyURL.User.Password()
		if len(user) == 0 || len(user) > 255 || len(password) > 255 {
			return nil, errors.New("invalid SOCKS5 credentials")
		}
		auth := []byte{1, byte(len(user))}
		auth = append(auth, user...)
		auth = append(auth, byte(len(password)))
		auth = append(auth, password...)
		if _, err = conn.Write(auth); err != nil {
			return nil, err
		}
		result := make([]byte, 2)
		if _, err = io.ReadFull(conn, result); err != nil {
			return nil, err
		}
		if result[0] != 1 || result[1] != 0 {
			return nil, errors.New("SOCKS5 authentication failed")
		}
	} else if selection[1] != 0 {
		return nil, errors.New("SOCKS5 proxy selected an unsupported method")
	}

	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("invalid SOCKS5 target port")
	}
	request := []byte{5, 1, 0}
	if ip := net.ParseIP(host); ip != nil {
		if ipv4 := ip.To4(); ipv4 != nil {
			request = append(request, 1)
			request = append(request, ipv4...)
		} else {
			request = append(request, 4)
			request = append(request, ip.To16()...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return nil, errors.New("invalid SOCKS5 target host")
		}
		request = append(request, 3, byte(len(host)))
		request = append(request, host...)
	}
	request = append(request, byte(port>>8), byte(port))
	if _, err = conn.Write(request); err != nil {
		return nil, err
	}
	bound := make([]byte, 4)
	if _, err = io.ReadFull(conn, bound); err != nil {
		return nil, err
	}
	if bound[0] != 5 || bound[1] != 0 {
		return nil, fmt.Errorf("SOCKS5 CONNECT rejected with code %d", bound[1])
	}
	var addrLen int
	switch bound[3] {
	case 1:
		addrLen = net.IPv4len
	case 4:
		addrLen = net.IPv6len
	case 3:
		length := []byte{0}
		if _, err = io.ReadFull(conn, length); err != nil {
			return nil, err
		}
		addrLen = int(length[0])
	default:
		return nil, errors.New("invalid SOCKS5 response address type")
	}
	if _, err = io.CopyN(io.Discard, conn, int64(addrLen+2)); err != nil {
		return nil, err
	}
	if err = conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	ok = true
	return conn, nil
}
