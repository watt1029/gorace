package main

import "sync"

var g int

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { g++ }()
		}()
	}
	wg.Wait()
	_ = g
}
