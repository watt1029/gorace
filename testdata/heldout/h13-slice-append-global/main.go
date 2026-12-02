package main

import "sync"

var data []int

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data = append(data, i)
		}(i)
	}
	wg.Wait()
	_ = data
}
