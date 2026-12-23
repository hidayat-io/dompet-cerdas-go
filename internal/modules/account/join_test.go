package account

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeFirestore serves just enough of the wire protocol for the join flow and
// records the writes the real client library sends.
type fakeFirestore struct {
	pb.UnimplementedFirestoreServer
	sharedDoc *pb.Document
	writes    []*pb.Write
}

func (f *fakeFirestore) RunQuery(req *pb.RunQueryRequest, stream pb.Firestore_RunQueryServer) error {
	res := &pb.RunQueryResponse{ReadTime: timestamppb.Now()}
	if req.GetStructuredQuery().From[0].CollectionId == "sharedAccounts" {
		res.Document = f.sharedDoc
	}
	return stream.Send(res)
}

func (f *fakeFirestore) BatchGetDocuments(req *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	for _, name := range req.Documents {
		if err := stream.Send(&pb.BatchGetDocumentsResponse{
			Result:   &pb.BatchGetDocumentsResponse_Missing{Missing: name},
			ReadTime: timestamppb.Now(),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeFirestore) Commit(_ context.Context, req *pb.CommitRequest) (*pb.CommitResponse, error) {
	f.writes = append(f.writes, req.Writes...)
	res := &pb.CommitResponse{CommitTime: timestamppb.Now()}
	for range req.Writes {
		res.WriteResults = append(res.WriteResults, &pb.WriteResult{UpdateTime: timestamppb.Now()})
	}
	return res, nil
}

func newFakeService(t *testing.T, fake *fakeFirestore) *Service {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterFirestoreServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	client, err := firestore.NewClient(context.Background(), "test", option.WithGRPCConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &Service{db: client}
}

func str(v string) *pb.Value {
	return &pb.Value{ValueType: &pb.Value_StringValue{StringValue: v}}
}

func TestJoinSharedAccountByCodeWritesMembership(t *testing.T) {
	fake := &fakeFirestore{sharedDoc: &pb.Document{
		Name:       "projects/test/databases/(default)/documents/sharedAccounts/s1",
		CreateTime: timestamppb.Now(),
		UpdateTime: timestamppb.Now(),
		Fields: map[string]*pb.Value{
			"name":                str("Keuangan Bersama"),
			"ownerUserId":         str("owner"),
			"inviteCode":          str("ABCD2345"),
			"inviteCodeExpiresAt": str(time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)),
		},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	result, err := newFakeService(t, fake).JoinSharedAccountByCode(ctx, "u2", "abcd2345", "", "Budi")
	if err != nil {
		t.Fatalf("join failed: %v", err)
	}
	if result["role"] != "MEMBER" || result["sharedAccountId"] != "s1" {
		t.Errorf("unexpected result: %v", result)
	}

	var member *pb.Document
	for _, write := range fake.writes {
		if strings.HasSuffix(write.GetUpdate().GetName(), "/sharedAccounts/s1/members/u2") {
			member = write.GetUpdate()
		}
	}
	if len(fake.writes) != 3 || member == nil {
		t.Fatalf("want 3 writes including the member document, got %v", fake.writes)
	}
	for field, want := range map[string]string{"userId": "u2", "role": "MEMBER", "displayName": "Budi"} {
		if got := member.Fields[field].GetStringValue(); got != want {
			t.Errorf("member.%s = %q, want %q", field, got, want)
		}
	}
	if member.Fields["joinedAt"].GetStringValue() == "" {
		t.Error("member.joinedAt is empty")
	}
	if _, ok := member.Fields["email"]; ok {
		t.Error("empty email must not overwrite a stored one")
	}
}
