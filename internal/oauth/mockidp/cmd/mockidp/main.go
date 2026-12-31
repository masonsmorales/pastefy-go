// Command mockidp serves the mock identity provider over HTTPS for end-to-end sign-in tests. Point the provider host
// names at its address (for example with a private /etc/hosts in a mount namespace) and trust the certificate it
// writes.
package main

import (
	"crypto/tls"
	"flag"
	"log"
	"net"
	"net/http"
	"os"

	"github.com/masonsmorales/pastefy-go/internal/oauth/mockidp"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:443", "address to listen on")
	certOut := flag.String("cert-out", "mock-ca.pem", "where to write the certificate (PEM) clients should trust")
	flag.Parse()

	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatal(err)
	}
	cert, certPEM, err := mockidp.Certificate(mockidp.Hosts, net.ParseIP(host))
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*certOut, certPEM, 0o644); err != nil {
		log.Fatal(err)
	}
	idp, err := mockidp.New()
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{
		Addr: *addr,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.Printf("%s %s%s", r.Method, r.Host, r.URL.Path)
			idp.ServeHTTP(w, r)
		}),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}
	log.Printf("mock idp up on %s", *addr)
	log.Fatal(srv.ListenAndServeTLS("", ""))
}
