package main

import "sync"

type cell struct{ v int }

var c = &cell{}

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.v++
		}()
	}
	wg.Wait()
	_ = c.v
}
