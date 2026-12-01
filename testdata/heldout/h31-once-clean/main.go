package main

import "sync"

var (
	g    int
	once sync.Once
)

func main() {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		once.Do(func() { g = 1 })
	}()
	go func() {
		defer wg.Done()
		once.Do(func() {})
		_ = g
	}()
	wg.Wait()
}
