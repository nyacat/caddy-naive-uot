// Command udpecho is the UDP helper for test/smoke.sh.
//
//	udpecho serve ADDR...        answer every datagram with the same payload
//	udpecho ask ADDR PAYLOAD     send PAYLOAD to ADDR and print the reply;
//	                             exit 1 if none arrives within two seconds
package main

import (
	"fmt"
	"net"
	"os"
	"time"
)

func main() {
	if len(os.Args) >= 3 && os.Args[1] == "serve" {
		serve(os.Args[2:])
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "ask" {
		ask(os.Args[2], os.Args[3])
		return
	}
	fmt.Fprintln(os.Stderr, "usage: udpecho serve ADDR... | udpecho ask ADDR PAYLOAD")
	os.Exit(2)
}

func serve(addrs []string) {
	for _, addr := range addrs {
		conn, err := net.ListenPacket("udp", addr)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		go func() {
			buffer := make([]byte, 65535)
			for {
				n, from, err := conn.ReadFrom(buffer)
				if err != nil {
					return
				}
				_, _ = conn.WriteTo(buffer[:n], from)
			}
		}()
	}
	select {}
}

func ask(addr, payload string) {
	conn, err := net.Dial("udp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(payload)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buffer := make([]byte, 65535)
	n, err := conn.Read(buffer)
	if err != nil {
		os.Exit(1)
	}
	fmt.Println(string(buffer[:n]))
}
