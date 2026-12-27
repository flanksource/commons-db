//go:build curl_sftp

package curl

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

var _ = Describe("SFTP-enabled curl", func() {
	It("retrieves a file from a loopback SSH subsystem", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "report"), []byte("ready"), 0600)).To(Succeed())
		_, key, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).NotTo(HaveOccurred())
		signer, err := ssh.NewSignerFromKey(key)
		Expect(err).NotTo(HaveOccurred())
		cfg := &ssh.ServerConfig{PasswordCallback: func(user ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if user.User() == "tester" && string(p) == "sample" {
				return nil, nil
			}
			return nil, fmt.Errorf("wrong credentials")
		}}
		cfg.AddHostKey(signer)
		listener := listen()
		done := make(chan struct{})
		go func() { defer close(done); serveSFTP(listener, cfg, dir) }()
		client, err := NewClient(Options{Timeout: "5s", Executable: os.Getenv("CURL_SFTP_EXECUTABLE")})
		Expect(err).NotTo(HaveOccurred())
		res, err := client.SFTP(ctx, SFTPRequest{URL: "sftp://" + listener.Addr().String() + "/~/report", Username: "tester", Password: "sample", TLS: &TLSOptions{InsecureSkipVerify: ptr(true)}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.AsString()).To(Equal("ready"))
		Eventually(done).Should(BeClosed())
	})
})

func serveSFTP(listener net.Listener, cfg *ssh.ServerConfig, dir string) {
	defer GinkgoRecover()
	conn, err := listener.Accept()
	Expect(err).NotTo(HaveOccurred())
	defer conn.Close()
	Expect(conn.SetDeadline(time.Now().Add(6 * time.Second))).To(Succeed())
	_, channels, requests, err := ssh.NewServerConn(conn, cfg)
	Expect(err).NotTo(HaveOccurred())
	go ssh.DiscardRequests(requests)
	ch, ok := <-channels
	Expect(ok).To(BeTrue())
	channel, reqs, err := ch.Accept()
	Expect(err).NotTo(HaveOccurred())
	defer channel.Close()
	req := <-reqs
	Expect(req.Type).To(Equal("subsystem"))
	Expect(req.Reply(true, nil)).To(Succeed())
	server, err := sftp.NewServer(channel, sftp.WithServerWorkingDirectory(dir), sftp.ReadOnly())
	Expect(err).NotTo(HaveOccurred())
	Expect(server.Serve()).To(Succeed())
}
