package main

import "sync"

type T struct{ a, b int }

func main() {
	ch := make(chan *T)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		t := &T{a: 1}
		t.b = 2
		ch <- t
	}()
	go func() {
		defer wg.Done()
		t := <-ch
		_ = t.a + t.b
	}()
	wg.Wait()
}
