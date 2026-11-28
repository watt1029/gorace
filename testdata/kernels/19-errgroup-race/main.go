package main

import "golang.org/x/sync/errgroup"

var counter int

func main() {
	var g errgroup.Group
	for i := 0; i < 2; i++ {
		g.Go(func() error {
			counter++
			return nil
		})
	}
	_ = g.Wait()
}

