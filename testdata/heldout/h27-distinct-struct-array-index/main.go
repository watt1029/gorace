package main

import "sync"

type T struct{ f int }

var arr [8]T

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			arr[i].f = i
		}(i)
	}
	wg.Wait()
}
