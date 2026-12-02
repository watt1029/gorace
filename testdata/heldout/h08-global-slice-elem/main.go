package main

import "sync"

type T struct{ f int }

var items = make([]T, 4)

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items[0].f++
		}()
	}
	wg.Wait()
	_ = items[0].f
}
