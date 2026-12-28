package spiffe_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/flanksource/commons-db/cloud/spiffe"
)

func TestSPIFFE(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "SPIFFE")
}

type workloadAPI struct {
	workload.UnimplementedSpiffeWorkloadAPIServer
	key *ecdsa.PrivateKey
}

func (w workloadAPI) FetchJWTSVID(_ context.Context, request *workload.JWTSVIDRequest) (*workload.JWTSVIDResponse, error) {
	id := request.GetSpiffeId()
	switch id {
	case "":
		id = "spiffe://acme.dev/default"
	case "spiffe://acme.dev/orders":
	default:
		return nil, status.Error(codes.PermissionDenied, "no identity issued")
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"sub": id, "aud": request.GetAudience(), "exp": time.Now().Add(time.Minute).Unix()})
	token.Header["kid"] = "k"
	value, err := token.SignedString(w.key)
	if err != nil {
		return nil, err
	}
	return &workload.JWTSVIDResponse{Svids: []*workload.JWTSVID{{SpiffeId: id, Svid: value}}}, nil
}

var _ = Describe("a JWT-SVID", func() {
	var socket string

	BeforeEach(func() {
		GinkgoT().Setenv(spiffe.SocketEnv, "")
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		Expect(err).NotTo(HaveOccurred())
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		server := grpc.NewServer()
		workload.RegisterSpiffeWorkloadAPIServer(server, workloadAPI{key: key})
		go func() { _ = server.Serve(listener) }()
		DeferCleanup(server.Stop)
		socket = "tcp://" + listener.Addr().String()
	})

	claims := func(token string) jwt.MapClaims {
		GinkgoHelper()
		out := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(token, out)
		Expect(err).NotTo(HaveOccurred())
		return out
	}

	It("is of the workload's default ID, or of the one asked for", func(ctx SpecContext) {
		token, err := spiffe.Token(ctx, spiffe.TokenOptions{Socket: socket, Audience: "sts"})
		Expect(err).NotTo(HaveOccurred())
		Expect(claims(token)).To(And(HaveKeyWithValue("sub", "spiffe://acme.dev/default"), HaveKeyWithValue("aud", ConsistOf("sts"))))
		GinkgoT().Setenv(spiffe.SocketEnv, socket)
		token, err = spiffe.Token(ctx, spiffe.TokenOptions{ID: "spiffe://acme.dev/orders", Audience: "sts"})
		Expect(err).NotTo(HaveOccurred())
		Expect(claims(token)).To(HaveKeyWithValue("sub", "spiffe://acme.dev/orders"))
	})

	It("says why there is none", func(ctx SpecContext) {
		for want, options := range map[string]spiffe.TokenOptions{
			"needs an audience":  {Socket: socket},
			"want a socket":      {Audience: "sts"},
			"invalid ID":         {Socket: socket, Audience: "sts", ID: "orders"},
			"no identity issued": {Socket: socket, Audience: "sts", ID: "spiffe://acme.dev/other"},
		} {
			_, err := spiffe.Token(ctx, options)
			Expect(err).To(MatchError(ContainSubstring(want)))
		}
	})
})
