package main

import "sync"

type T struct{ a int }

func main() {
	ch := make(chan *T)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		t := &T{}
		ch <- t
		t.a = 1 // 写在 send 之后
	}()
	go func() {
		defer wg.Done()
		t := <-ch
		t.a = 2
	}()
	wg.Wait()
}
