package main

import (
	"sync"
	"sync/atomic"
)

type task struct{ n int }

var sink int32

func handle(i int, wg *sync.WaitGroup, inner *sync.WaitGroup) {
	defer wg.Done()
	t := task{}
	t.n = i
	inner.Add(1)
	go func() {
		defer inner.Done()
		atomic.AddInt32(&sink, int32(t.n)) // 读 t.n；sink 原子写
	}()
}

func main() {
	var wg, inner sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go handle(i, &wg, &inner)
	}
	wg.Wait()
	inner.Wait()
	_ = sink
}
