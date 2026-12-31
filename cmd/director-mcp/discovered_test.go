// Connections use only the servers NATS_URL lists, not ones a broker announces
// (aae-orc-54ow0).
package main

import (
	"bufio"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// announcingBroker announces a second server and then refuses the login.
// dialled reports whether anything connected to that second server.
func announcingBroker(t *testing.T) (url string, dialled func() bool) {
	t.Helper()
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	first, second := listen(), listen()
	reached := make(chan struct{}, 1)
	go func() {
		c, err := second.Accept()
		if err != nil {
			return
		}
		c.Close()
		reached <- struct{}{}
	}()
	go func() {
		c, err := first.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, `INFO {"server_id":"fake","version":"2.14.0","proto":1,"headers":true,"max_payload":1048576,"nonce":"zz","connect_urls":[%q]}`+"\r\n", second.Addr().String())
		in := bufio.NewScanner(c)
		for in.Scan() {
			if strings.TrimSpace(in.Text()) == "PING" {
				fmt.Fprint(c, "-ERR 'Authorization Violation'\r\n")
			}
		}
	}()
	return "nats://" + first.Addr().String(), func() bool {
		select {
		case <-reached:
			return true
		case <-time.After(500 * time.Millisecond):
			return false
		}
	}
}

func TestDialIgnoresAnAnnouncedServer(t *testing.T) {
	clearNatsEnv(t)
	t.Setenv("DIRECTOR_NATS_USER", "team-a")
	t.Setenv("DIRECTOR_NATS_PASS", "zz-pass")
	old := cliRefusedExit
	cliRefusedExit = func(int) {}
	defer func() { cliRefusedExit = old }()
	url, dialled := announcingBroker(t)
	nc, _, err := dial(url, Sender{AgentID: "zz"})
	if err == nil {
		nc.Close()
		t.Error("the refused login connected")
	}
	if dialled() {
		t.Error("dial connected to the announced server")
	}
}

func TestRefusedProbeIgnoresAnAnnouncedServer(t *testing.T) {
	clearNatsEnv(t)
	t.Setenv("DIRECTOR_NATS_USER", "team-a")
	t.Setenv("DIRECTOR_NATS_PASS", "zz-pass")
	url, dialled := announcingBroker(t)
	if err := refusedDial(url); err == nil {
		t.Error("the refused login connected")
	}
	if dialled() {
		t.Error("the probe connected to the announced server")
	}
}

func TestDialObserverIgnoresAnAnnouncedServer(t *testing.T) {
	seed := filepath.Join(t.TempDir(), "observer.nk")
	newSeedFile(t, seed)
	url, dialled := announcingBroker(t)
	nc, _, err := dialObserver(&observerConfig{url: url, nkeyPath: seed})
	if err == nil {
		nc.Close()
		t.Error("the refused login connected")
	}
	if dialled() {
		t.Error("dialObserver connected to the announced server")
	}
}

func TestDialHubIgnoresAnAnnouncedServer(t *testing.T) {
	seed := filepath.Join(t.TempDir(), "admin.nk")
	newSeedFile(t, seed)
	url, dialled := announcingBroker(t)
	nc, err := dialHub(hubCfg{adminURL: url}, seed, "", nil)
	if err == nil {
		nc.Close()
		t.Error("the refused login connected")
	}
	if dialled() {
		t.Error("dialHub connected to the announced server")
	}
}

// After a drop the connection still moves to another server NATS_URL lists, and
// not to one the brokers announce.
func TestDialMovesToAListedServerAndNotToAnAnnouncedOne(t *testing.T) {
	clearNatsEnv(t)
	oldWait, oldJitter := dialReconnectWait, dialReconnectJitter
	dialReconnectWait, dialReconnectJitter = 50*time.Millisecond, 0
	defer func() { dialReconnectWait, dialReconnectJitter = oldWait, oldJitter }()
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	announced := listen()
	reached := make(chan struct{}, 1)
	go func() {
		c, err := announced.Accept()
		if err != nil {
			return
		}
		c.Close()
		reached <- struct{}{}
	}()
	// Two listed brokers that accept the login. The client picks either first.
	type session struct {
		broker int
		conn   net.Conn
	}
	sessions := make(chan session, 8)
	serve := func(n int, l net.Listener) {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				fmt.Fprintf(c, `INFO {"server_id":"fake%d","version":"2.14.0","proto":1,"headers":true,"max_payload":1048576,"connect_urls":[%q]}`+"\r\n", n, announced.Addr().String())
				in := bufio.NewScanner(c)
				for in.Scan() {
					if strings.TrimSpace(in.Text()) == "PING" {
						fmt.Fprint(c, "PONG\r\n")
						sessions <- session{n, c}
					}
				}
			}()
		}
	}
	a, b := listen(), listen()
	go serve(0, a)
	go serve(1, b)
	nc, _, err := dial("nats://"+a.Addr().String()+",nats://"+b.Addr().String(), Sender{AgentID: "zz"})
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	next := func() session {
		t.Helper()
		select {
		case s := <-sessions:
			return s
		case <-time.After(10 * time.Second):
			t.Fatal("no session on a listed broker")
			return session{}
		}
	}
	first := next()
	first.conn.Close()
	if second := next(); second.broker == first.broker {
		t.Errorf("the reconnect went back to broker %d, not the other listed one", second.broker)
	}
	select {
	case <-reached:
		t.Error("the connection moved to the announced server")
	case <-time.After(500 * time.Millisecond):
	}
}
