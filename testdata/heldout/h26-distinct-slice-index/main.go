package main

import "sync"

var data = make([]int, 8)

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data[i] = i
		}(i)
	}
	wg.Wait()
}
