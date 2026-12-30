// Command start starts Jentera in a pretend world, to try it with the web app: make mock.
package main

import (
	"cmp"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/alphanusa/public_jentera_be/test/mock"
)

func main() {
	w := &mock.World{Root: ".", Issuer: "http://localhost:9400", SSHPort: "2222", DBPort: "55434",
		API: "http://localhost:" + cmp.Or(os.Getenv("BIND_PORT"), "8080"), PublicURL: cmp.Or(os.Getenv("PUBLIC_URL"), "http://localhost:5173")}
	if err := run(w); err != nil {
		w.Stop()
		log.Fatal(err)
	}
	w.Stop()
}

func run(w *mock.World) error {
	fmt.Println("Menyiapkan penyedia login, server SSH, dan database tiruan...")
	if err := w.Start("jentera-mock"); err != nil {
		return err
	}
	if err := w.StartAPI(); err != nil {
		return err
	}
	fmt.Printf(`
Jentera tiruan siap. Tekan Ctrl+C untuk berhenti dan menghapus semuanya.

  API                 %s
  Web (PUBLIC_URL)    %s   jalankan frontend di sini, dengan JENTERA_API=%s
  Penyedia login      %s   tanpa password, tinggal pilih orangnya
  Server SSH          host 127.0.0.1, port %s

Setelah menambah server di web, jalankan perintah instalasinya sebagai root di server tiruan:

  docker exec -it jentera-mock-server bash

`, w.API, w.PublicURL, w.API, w.Issuer, w.SSHPort)
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	return nil
}
