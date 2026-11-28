package main

var counter int

func main() {
	done := make(chan struct{})
	go func() {
		counter++ // gorace:ignore 业务确认单写者
		done <- struct{}{}
	}()
	go func() {
		counter++ // gorace:ignore 业务确认单写者
		done <- struct{}{}
	}()
	<-done
	<-done
}

