package main

import (
	"sync"
	"sync/atomic"
)

type task struct{ n int }

var sink int64

func main() {
	var wg, inner sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			t := task{}
			set := func() { t.n = i }
			set()
			inner.Add(1)
			go func() {
				defer inner.Done()
				atomic.AddInt64(&sink, int64(t.n)) // 读 t.n；sink 用原子写避免混淆
			}()
		}(i)
	}
	wg.Wait()
	inner.Wait()
	_ = atomic.LoadInt64(&sink)
}
