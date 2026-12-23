// Package firestoretest connects tests to the Firestore emulator.
//
// Run them with the emulator up:
//
//	firebase emulators:start --only firestore
//	FIRESTORE_EMULATOR_HOST=127.0.0.1:8080 go test ./...
//
// Without FIRESTORE_EMULATOR_HOST these tests are skipped.
package firestoretest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// Faults makes chosen requests fail, to test what happens when Firestore does.
type Faults struct {
	// Commit is called with the documents a commit would write.
	Commit func(paths []string) error
	// Read is called with the documents or parent path a read asks for.
	Read func(paths []string) error
}

// Unavailable is the error Firestore returns when it cannot be reached. The
// client retries that code itself, so a non-retried one is used to stay fast.
var Unavailable = status.Error(codes.PermissionDenied, "injected fault")

// New returns a client on an empty project of its own, so tests cannot see each
// other's documents.
func New(t *testing.T, faults *Faults) *firestore.Client {
	t.Helper()
	host := os.Getenv("FIRESTORE_EMULATOR_HOST")
	if host == "" {
		t.Skip("FIRESTORE_EMULATOR_HOST is not set")
	}
	if faults == nil {
		faults = &Faults{}
	}

	unary := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if commit, ok := req.(*pb.CommitRequest); ok && faults.Commit != nil {
			var paths []string
			for _, write := range commit.Writes {
				name := write.GetUpdate().GetName()
				if name == "" {
					name = write.GetDelete()
				}
				paths = append(paths, relative(name))
			}
			if err := faults.Commit(paths); err != nil {
				if len(commit.Transaction) > 0 {
					// A commit the server rejects also releases its locks.
					rollback := &pb.RollbackRequest{Database: commit.Database, Transaction: commit.Transaction}
					_, _ = pb.NewFirestoreClient(cc).Rollback(ctx, rollback)
				}
				return err
			}
		}
		return invoke(ctx, method, req, reply, cc, opts...)
	}
	stream := func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		s, err := streamer(ctx, desc, cc, method, opts...)
		return &faultyStream{ClientStream: s, faults: faults}, err
	}

	conn, err := grpc.NewClient(host,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(ownerCredentials{}),
		grpc.WithUnaryInterceptor(unary),
		grpc.WithStreamInterceptor(stream))
	if err != nil {
		t.Fatal(err)
	}
	project := "t-" + strings.ToLower(strings.NewReplacer("/", "-", "_", "-").Replace(t.Name())) + "-" + time.Now().Format("150405.000000")
	client, err := firestore.NewClient(context.Background(), strings.ReplaceAll(project, ".", "-"), option.WithGRPCConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

type faultyStream struct {
	grpc.ClientStream
	faults *Faults
}

func (s *faultyStream) SendMsg(m any) error {
	if s.faults.Read != nil {
		var paths []string
		switch req := m.(type) {
		case *pb.BatchGetDocumentsRequest:
			for _, name := range req.Documents {
				paths = append(paths, relative(name))
			}
		case *pb.RunQueryRequest:
			for _, from := range req.GetStructuredQuery().GetFrom() {
				paths = append(paths, relative(req.Parent+"/"+from.CollectionId))
			}
		}
		if len(paths) > 0 {
			if err := s.faults.Read(paths); err != nil {
				return err
			}
		}
	}
	return s.ClientStream.SendMsg(m)
}

func relative(name string) string {
	if _, path, ok := strings.Cut(name, "/documents/"); ok {
		return path
	}
	return name
}

type ownerCredentials struct{}

func (ownerCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer owner"}, nil
}
func (ownerCredentials) RequireTransportSecurity() bool { return false }

// Seed writes documents given as path -> fields.
func Seed(t *testing.T, client *firestore.Client, docs map[string]map[string]any) {
	t.Helper()
	for path, data := range docs {
		if _, err := client.Doc(path).Set(context.Background(), data); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}
}
