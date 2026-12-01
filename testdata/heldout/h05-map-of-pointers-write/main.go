package main

import "sync"

type T struct{ n int }

var m = map[string]*T{"a": {}}

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m["a"].n++
		}()
	}
	wg.Wait()
	_ = m["a"].n
}
