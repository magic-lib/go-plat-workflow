package web

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// 退出时先等在途请求（如正在执行的根链）处理完，再返回，不能把执行到一半的请求打断。
func TestShutdownWaitsInFlightRequest(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(w, "done")
	})
	srv := &http.Server{Handler: mux}
	ws := &WebServer{httpSrv: srv}
	go func() { _ = srv.Serve(ln) }()

	type result struct {
		body string
		err  error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/slow")
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		resCh <- result{body: string(b), err: err}
	}()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	begin := time.Now()
	if err := ws.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if time.Since(begin) < 200*time.Millisecond {
		t.Fatalf("Shutdown 没有等待在途请求就返回了")
	}
	r := <-resCh
	if r.err != nil || r.body != "done" {
		t.Fatalf("在途请求应正常完成: body=%q err=%v", r.body, r.err)
	}
	// 关闭后不再接收新请求
	if _, err := http.Get("http://" + ln.Addr().String() + "/slow"); err == nil {
		t.Fatal("关闭后不应再接收新请求")
	}
}
