package main

import (
	"sync"
	"sync/atomic"
)

var n int64

func main() {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); atomic.AddInt64(&n, 1) }()
	go func() { defer wg.Done(); n++ }() // 普通写与原子写混用：竞态
	wg.Wait()
}

