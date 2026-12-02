package main

import "sync"

func worker(p *int, wg *sync.WaitGroup) {
	defer wg.Done()
	*p++
}

func main() {
	var x int
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go worker(&x, &wg)
	}
	wg.Wait()
	_ = x
}
