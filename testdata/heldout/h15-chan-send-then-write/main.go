package main

import "sync"

var x int

func main() {
	ch := make(chan struct{}, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ch <- struct{}{}
		x = 1 // 写在 send 之后，不被 send→recv 边覆盖
	}()
	go func() {
		defer wg.Done()
		<-ch
		_ = x
	}()
	wg.Wait()
}
