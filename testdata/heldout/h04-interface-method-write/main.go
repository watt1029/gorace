package main

import "sync"

type C struct{ n int }

func (c *C) Inc() { c.n++ }

type I interface{ Inc() }

func main() {
	var wg sync.WaitGroup
	c := &C{}
	var i I = c
	for k := 0; k < 4; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			i.Inc()
		}()
	}
	wg.Wait()
	_ = c.n
}
