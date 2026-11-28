package main

type S struct{ a, b int }

func main() {
	s := &S{}
	done := make(chan struct{})
	go func() { s.a++; done <- struct{}{} }()
	go func() { s.b++; done <- struct{}{} }()
	<-done
	<-done
}

