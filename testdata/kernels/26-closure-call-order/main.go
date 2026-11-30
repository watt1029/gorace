package main

import "sync"

type task struct{ n int }

var sink int

func main() {
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			t := task{}
			set := func() { t.n = i }
			set() // 本地闭包直调：写发生在 spawn 之前
			go func() { sink = t.n }()
		}(i)
	}
	wg.Wait()
}
