package main

import "sync"

var x int

func main() {
	ch := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		x = 1
		ch <- struct{}{}
	}()
	go func() {
		defer wg.Done()
		<-ch
		_ = x // 受 HB 保护
	}()
	go func() {
		defer wg.Done()
		_ = x // 不受保护：与写竞争
	}()
	wg.Wait()
}
