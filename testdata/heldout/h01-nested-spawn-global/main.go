package main

import "sync"

var sink int

func main() {
	var wg, inner sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			inner.Add(1)
			go func() {
				defer inner.Done()
				sink = i // 4 个内层协程无保护写全局
			}()
		}(i)
	}
	wg.Wait()
	inner.Wait()
	_ = sink
}
