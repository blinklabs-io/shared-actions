package main

import (
	"os"
	"os/signal"
	"syscall"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/widget"
)

func main() {
	a := app.NewWithID("test.example.package-fixture")
	w := a.NewWindow("Linux package fixture")
	w.SetContent(widget.NewLabel("Package desktop verification"))
	w.Resize(fyne.NewSize(400, 200))
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	go func() { <-signals; fyne.Do(a.Quit) }()
	w.ShowAndRun()
}
