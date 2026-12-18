package ros

import (
	"bufio"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
)

func readWord(r *bufio.Reader) (string, error) {
	b, err := r.ReadByte()
	if err != nil {
		return "", err
	}
	n := int(b)
	switch {
	case b&0x80 == 0:
	case b&0xC0 == 0x80:
		b2, _ := r.ReadByte()
		n = int(b&^0xC0)<<8 | int(b2)
	default:
		panic("panjang kata tidak didukung di tes")
	}
	buf := make([]byte, n)
	_, err = io.ReadFull(r, buf)
	return string(buf), err
}

func writeWord(w io.Writer, s string) {
	n := len(s)
	if n < 0x80 {
		w.Write([]byte{byte(n)})
	} else {
		w.Write([]byte{byte(n>>8) | 0x80, byte(n)})
	}
	io.WriteString(w, s)
}

func writeSentence(w io.Writer, words ...string) {
	for _, s := range words {
		writeWord(w, s)
	}
	w.Write([]byte{0})
}

// fakeAPI: server API RouterOS minimal (login, print, add) untuk menguji klien API sungguhan.
func fakeAPI(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					var words []string
					for {
						wd, err := readWord(r)
						if err != nil {
							return
						}
						if wd == "" {
							break
						}
						words = append(words, wd)
					}
					tag := ""
					for _, wd := range words {
						if strings.HasPrefix(wd, ".tag=") {
							tag = wd
						}
					}
					reply := func(ws ...string) {
						if tag != "" {
							ws = append(ws, tag)
						}
						writeSentence(c, ws...)
					}
					switch words[0] {
					case "/login":
						reply("!done")
					case "/system/identity/print":
						reply("!re", "=name=MikroTik")
						reply("!done")
					case "/ip/hotspot/user/print":
						for i := 0; i < 3; i++ {
							reply("!re", "=.id=*"+strconv.Itoa(i+1), "=name=u"+strconv.Itoa(i))
						}
						reply("!done")
					case "/ip/hotspot/user/add":
						reply("!done", "=ret=*A1")
					default:
						reply("!trap", "=message=no such command")
						reply("!done")
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func TestAPIClient(t *testing.T) {
	addr := fakeAPI(t)
	host, port, _ := net.SplitHostPort(addr)
	p, _ := strconv.Atoi(port)
	c, err := Dial(Config{Host: host, Port: p, Username: "a", Password: "b", Type: "api"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	users, err := c.Print("/ip/hotspot/user", map[string]string{"profile": "x"}, ".id", "name")
	if err != nil || len(users) != 3 || users[2]["name"] != "u2" {
		t.Fatalf("print: %v %v", users, err)
	}
	id, err := c.Add("/ip/hotspot/user", map[string]string{"name": "z"})
	if err != nil || id != "*A1" {
		t.Fatalf("add: %q %v", id, err)
	}
	_, err = c.Exec("/tidak/ada", nil)
	if err == nil || IsConnErr(err) {
		t.Fatalf("galat perangkat harus DeviceError, dapat %v", err)
	}
}
