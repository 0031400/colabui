package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

func handleDial(cid string) {
	localConn, err := net.DialTimeout("tcp", net.JoinHostPort(comfyHost, comfyPort), 5*time.Second)
	if err != nil {
		log.Printf("[dial %s] local comfyui error: %v", cid, err)
		return
	}

	u, err := url.Parse(publicURL)
	if err != nil {
		_ = localConn.Close()
		return
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}

	var remoteConn net.Conn
	if u.Scheme == "https" {
		remoteConn, err = tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", net.JoinHostPort(host, port), &tls.Config{ServerName: host})
	} else {
		remoteConn, err = net.DialTimeout("tcp", net.JoinHostPort(host, port), 10*time.Second)
	}
	if err != nil {
		_ = localConn.Close()
		log.Printf("[dial %s] remote connect error: %v", cid, err)
		return
	}

	reqPath := fmt.Sprintf("/api/tunnel/data?%s&cid=%s", authQuery(), url.QueryEscape(cid))
	hdr := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: colabui-tunnel\r\nContent-Length: 0\r\n\r\n", reqPath, u.Host)
	if _, err := remoteConn.Write([]byte(hdr)); err != nil {
		_ = localConn.Close()
		_ = remoteConn.Close()
		return
	}

	br := bufio.NewReader(remoteConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		_ = localConn.Close()
		_ = remoteConn.Close()
		return
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" || line == "\n" {
			break
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(localConn, br)
		_ = localConn.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(remoteConn, localConn)
		_ = remoteConn.Close()
	}()
	wg.Wait()
}
