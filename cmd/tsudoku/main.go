// Command tsudoku runs a tsudoku client or server.
//
//	tsudoku keygen        print a new key pair and its credential
//	tsudoku -c FILE       run with the JSON configuration in FILE
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"

	"github.com/SUDOKU-ASCII/tsudoku/proxy"
	"github.com/SUDOKU-ASCII/tsudoku/session"
)

// config is the configuration file. A server sets users; a client sets
// server and server-key.
type config struct {
	Listen      string   `json:"listen"`
	PrivateKey  string   `json:"private-key"`
	PaddingRate float64  `json:"padding-rate"`
	UDP         bool     `json:"udp"`        // native UDP; off: UDP over TCP
	Users       []string `json:"users"`      // server: user credentials
	Server      string   `json:"server"`     // client: server host:port
	ServerKey   string   `json:"server-key"` // client: server public key
	Conns       int      `json:"conns"`      // client: sessions in the pool
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "keygen" {
		priv, pub := session.GenerateKey()
		cred, _ := session.Credential(priv)
		fmt.Printf("private-key: %s\npublic-key:  %s\ncredential:  %s\n", priv, pub, cred)
		return
	}
	path := flag.String("c", "config.json", "configuration file")
	flag.Parse()
	b, err := os.ReadFile(*path)
	if err != nil {
		log.Fatal(err)
	}
	cfg := config{UDP: true, Conns: 2}
	if err := json.Unmarshal(b, &cfg); err != nil {
		log.Fatal(err)
	}
	if err := run(&cfg); err != nil {
		log.Fatal(err)
	}
}

func run(cfg *config) error {
	if cfg.PaddingRate < 0 || cfg.PaddingRate > 1 {
		return fmt.Errorf("padding-rate %v is outside [0, 1]", cfg.PaddingRate)
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	if cfg.Server == "" {
		hs, err := session.NewServer(cfg.PrivateKey, cfg.Users, cfg.PaddingRate)
		if err != nil {
			return err
		}
		srv := proxy.NewServer(hs)
		if cfg.UDP { // on the same port
			pc, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(ln.Addr().(*net.TCPAddr).AddrPort()))
			if err != nil {
				return err
			}
			go func() { log.Fatal(srv.ServeUDP(pc)) }()
		}
		return srv.Serve(ln)
	}
	hc, err := session.NewClient(cfg.ServerKey, cfg.PrivateKey, cfg.PaddingRate)
	if err != nil {
		return err
	}
	cl := proxy.NewClient(cfg.Server, hc, cfg.Conns)
	if cfg.UDP {
		cl.OpenUDP = cl.DialUDP
	}
	return cl.Serve(ln)
}
