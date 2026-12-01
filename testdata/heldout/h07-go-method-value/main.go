package main

import "sync"

type W struct{ n int }

func (w *W) Run() { w.n++ }

func main() {
	var wg sync.WaitGroup
	w := &W{}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.Run()
		}()
	}
	wg.Wait()
	_ = w.n
}
