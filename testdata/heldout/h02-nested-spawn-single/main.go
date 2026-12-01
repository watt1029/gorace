package main

import "sync"

var g int

func main() {
	var outer, inner sync.WaitGroup
	outer.Add(1)
	inner.Add(2)
	go func() {
		defer outer.Done()
		go func() { defer inner.Done(); g = 1 }()
		go func() { defer inner.Done(); g = 2 }()
	}()
	outer.Wait()
	inner.Wait()
	_ = g
}
