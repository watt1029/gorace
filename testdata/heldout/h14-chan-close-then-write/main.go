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
		close(ch)
	}()
	go func() {
		defer wg.Done()
		<-ch
		x = 2 // B 写
	}()
	go func() {
		defer wg.Done()
		<-ch
		_ = x // C 读：与 B 无 HB
	}()
	wg.Wait()
}
