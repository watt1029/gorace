package main

import "sync"

type task struct{ n int }

var sink int

func handle(i int, wg *sync.WaitGroup) {
	defer wg.Done()
	t := task{}
	t.n = i
	go func() { sink = t.n }()
}

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go handle(i, &wg)
	}
	wg.Wait()
}
