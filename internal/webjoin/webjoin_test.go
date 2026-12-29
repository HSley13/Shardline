package webjoin

import (
	"context"
	"io"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBytesFlowBothWays(t *testing.T) {
	l := NewListener()
	defer l.Close()
	srv := httptest.NewServer(l)
	defer srv.Close()
	go func() { // echo everything back, like a server reading and answering
		c, err := l.Accept()
		if err != nil {
			return
		}
		io.Copy(c, c)
		c.Close()
	}()

	dial, err := Dialer(srv.URL) // http://127.0.0.1:port, path defaults to /join
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dial(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	msg := make([]byte, 100_000) // larger than one frame read
	for i := range msg {
		msg[i] = byte(i)
	}
	go c.Write(msg)
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	for i := range got {
		if got[i] != msg[i] {
			t.Fatalf("byte %d differs", i)
		}
	}
}

func TestIsURL(t *testing.T) {
	for addr, want := range map[string]bool{
		"https://shardline.example.org": true, "wss://h/join": true, "http://localhost:7473": true,
		"localhost:7474": false, "coordinator:7474": false,
	} {
		if IsURL(addr) != want {
			t.Errorf("IsURL(%q) = %v", addr, !want)
		}
	}
	if _, err := Dialer("ftp://x"); err == nil {
		t.Error("an ftp address should be refused")
	}
}
