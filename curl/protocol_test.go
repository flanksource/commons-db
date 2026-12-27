package curl

import (
	"fmt"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"net"
	"net/textproto"
	"strings"
	"time"
)

func listen() net.Listener {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(listener.Close)
	return listener
}

func serve(listener net.Listener, dialog func(*textproto.Conn)) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer GinkgoRecover()
		defer close(done)
		conn, err := listener.Accept()
		Expect(err).NotTo(HaveOccurred())
		defer conn.Close()
		Expect(conn.SetDeadline(time.Now().Add(5 * time.Second))).To(Succeed())
		dialog(textproto.NewConn(conn))
	}()
	return done
}

var _ = Describe("local protocol clients", func() {
	var c *Client
	BeforeEach(func() {
		var err error
		c, err = NewClient(Options{Timeout: "4s"})
		Expect(err).NotTo(HaveOccurred())
	})
	It("uses the SMTP envelope and streams the message", func(ctx SpecContext) {
		listener := listen()
		done := serve(listener, func(conn *textproto.Conn) {
			Expect(conn.PrintfLine("220 example.test ready")).To(Succeed())
			Expect(conn.ReadLine()).To(HavePrefix("EHLO "))
			Expect(conn.PrintfLine("250 example.test")).To(Succeed())
			Expect(conn.ReadLine()).To(HavePrefix("MAIL FROM:<sender@example.test>"))
			Expect(conn.PrintfLine("250 OK")).To(Succeed())
			Expect(conn.ReadLine()).To(Equal("RCPT TO:<recipient@example.test>"))
			Expect(conn.PrintfLine("250 OK")).To(Succeed())
			Expect(conn.ReadLine()).To(Equal("DATA"))
			Expect(conn.PrintfLine("354 send")).To(Succeed())
			Expect(conn.ReadDotLines()).To(Equal([]string{"Subject: Test", "", "hello"}))
			Expect(conn.PrintfLine("250 sent")).To(Succeed())
			Expect(conn.ReadLine()).To(Equal("QUIT"))
			Expect(conn.PrintfLine("221 bye")).To(Succeed())
		})
		_, err := c.SMTP(ctx, SMTPRequest{URL: "smtp://" + listener.Addr().String(), SMTP: &SMTPOptions{MailFrom: "sender@example.test", MailRcpt: []string{"recipient@example.test"}}, Upload: strings.NewReader("Subject: Test\r\n\r\nhello\r\n")})
		Expect(err).NotTo(HaveOccurred())
		Eventually(done).Should(BeClosed())
	})
	It("downloads over passive FTP", func(ctx SpecContext) {
		listener, data := listen(), listen()
		done := serve(listener, func(conn *textproto.Conn) {
			Expect(conn.PrintfLine("220 FTP ready")).To(Succeed())
			for {
				line, err := conn.ReadLine()
				Expect(err).NotTo(HaveOccurred())
				verb, _, _ := strings.Cut(line, " ")
				switch verb {
				case "USER":
					err = conn.PrintfLine("230 logged in")
				case "PWD":
					err = conn.PrintfLine("257 \"/\"")
				case "EPSV":
					err = conn.PrintfLine("229 Passive (|||%d|)", data.Addr().(*net.TCPAddr).Port)
				case "TYPE":
					err = conn.PrintfLine("200 OK")
				case "SIZE":
					err = conn.PrintfLine("213 5")
				case "RETR":
					Expect(conn.PrintfLine("150 starting")).To(Succeed())
					stream, err := data.Accept()
					Expect(err).NotTo(HaveOccurred())
					_, err = fmt.Fprint(stream, "hello")
					Expect(err).NotTo(HaveOccurred())
					Expect(stream.Close()).To(Succeed())
					Expect(conn.PrintfLine("226 complete")).To(Succeed())
				case "QUIT":
					Expect(conn.PrintfLine("221 bye")).To(Succeed())
					return
				default:
					Fail("unexpected command " + verb)
				}
				Expect(err).NotTo(HaveOccurred())
			}
		})
		res, err := c.FTP(ctx, FTPRequest{URL: "ftp://" + listener.Addr().String() + "/file", Method: FTPNoCWD})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.AsString()).To(Equal("hello"))
		Eventually(done).Should(BeClosed())
	})
})
