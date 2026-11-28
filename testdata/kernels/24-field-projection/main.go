package main

type S struct{ A int }

var s S

func main() {
	done := make(chan struct{})
	go func() {
		s = S{A: 1}
		done <- struct{}{}
	}()
	go func() {
		_ = s.A
		done <- struct{}{}
	}()
	<-done
	<-done
}

