package main

import "sync"

var wg sync.WaitGroup
var data int

func main() {
	wg.Add(1)
	go func() {
		data = 42
		wg.Done()
	}()
	wg.Wait()
	println(data)
}

