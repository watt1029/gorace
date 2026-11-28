package main

type S struct{ n int }

func inc(s *S) { s.n++ }

func main() {
	s := &S{}
	done := make(chan struct{})
	go func() { inc(s); done <- struct{}{} }()
	go func() { inc(s); done <- struct{}{} }()
	<-done
	<-done
}

