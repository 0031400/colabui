package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

func handleDial(cid string) {
	localConn, err := net.DialTimeout("tcp", net.JoinHostPort(comfyHost, comfyPort), 5*time.Second)
	if err != nil {
		log.Printf("[dial %s] local comfyui error: %v", cid, err)
		return
	}

	wsURL := fmt.Sprintf("%s/api/tunnel/data?%s&cid=%s", toWSURL(publicURL), authQuery(), url.QueryEscape(cid))
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		ReadBufferSize:   64 * 1024,
		WriteBufferSize:  64 * 1024,
	}
	ws, _, err := dialer.Dial(wsURL, nil)
	if err != nil {
		_ = localConn.Close()
		log.Printf("[dial %s] remote ws connect error: %v", cid, err)
		return
	}
	remoteConn := newWSNetConn(ws)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(localConn, remoteConn)
		_ = localConn.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(remoteConn, localConn)
		_ = remoteConn.Close()
	}()
	wg.Wait()
}
