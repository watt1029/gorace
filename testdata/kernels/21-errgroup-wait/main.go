package main

import "golang.org/x/sync/errgroup"

var data int

func main() {
	var g errgroup.Group
	g.Go(func() error {
		data = 42
		return nil
	})
	_ = g.Wait()
	println(data)
}

