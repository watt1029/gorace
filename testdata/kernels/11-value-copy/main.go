package main

type S struct{ n int }

func work(s S) {
	s.n++
	_ = s
}

func main() {
	s := S{}
	done := make(chan struct{})
	go func() { work(s); done <- struct{}{} }()
	go func() { work(s); done <- struct{}{} }()
	<-done
	<-done
}

