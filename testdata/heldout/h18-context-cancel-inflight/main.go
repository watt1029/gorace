package main

import (
	"context"
	"time"
)

func main() {
	var x int
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			default:
				x++
			}
		}
	}()
	time.Sleep(5 * time.Millisecond)
	cancel()
	for i := 0; i < 100; i++ {
		_ = x // 与仍在运行的写竞争（cancel 不建立 HB）
	}
	<-done
}
