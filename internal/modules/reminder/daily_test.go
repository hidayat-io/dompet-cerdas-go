package reminder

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
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/mthidayat/dompet-cerdas-go/internal/modules/account"
)

func TestHasTransactionToday(t *testing.T) {
	const today = "2026-10-16"
	tests := []struct {
		name      string
		path      string
		date      string
		creator   string
		want      bool
		bothUsers bool
	}{
		{name: "another shared member already recorded", path: "sharedAccounts/family/transactions", date: today, creator: "u2", want: true, bothUsers: true},
		{name: "shared entry without creator still counts", path: "sharedAccounts/family/transactions", date: today, want: true, bothUsers: true},
		{name: "yesterdays shared entry does not count", path: "sharedAccounts/family/transactions", date: "2026-10-15", creator: "u2"},
		{name: "unrelated shared account does not count", path: "sharedAccounts/unrelated/transactions", date: today, creator: "u2"},
		{name: "own private entry counts", path: "users/u1/accounts/private/transactions", date: today, creator: "u1", want: true},
		{name: "another creator in private account does not count", path: "users/u1/accounts/private/transactions", date: today, creator: "u2"},
		{name: "another users private account does not count", path: "users/u2/accounts/private/transactions", date: today, creator: "u2"},
		{name: "own legacy entry counts", path: "users/u1/transactions", date: today, creator: "u1", want: true},
		{name: "another creator in legacy account does not count", path: "users/u1/transactions", date: today, creator: "u2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			docs := []*pb.Document{
				reminderTestDocument("users/u1/accounts/private", map[string]string{"createdAt": "2026-01-01", "name": "Private"}),
				reminderTestDocument("users/u1/accounts/shared", map[string]string{"createdAt": "2026-01-02", "sharedAccountId": "family"}),
				reminderTestDocument("users/u2/accounts/shared", map[string]string{"createdAt": "2026-01-02", "sharedAccountId": "family"}),
			}
			fields := map[string]string{"date": tt.date, "createdAt": today + "T01:00:00.000Z"}
			if tt.creator != "" {
				fields["createdByUserId"] = tt.creator
			}
			docs = append(docs, reminderTestDocument(tt.path+"/tx", fields))
			db := reminderTestClient(t, docs)
			cm := &CronManager{db: db, accountService: account.NewService(db)}
			users := []string{"u1"}
			if tt.bothUsers {
				users = append(users, "u2")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, userID := range users {
				got, err := cm.hasTransactionToday(ctx, userID, today)
				if err != nil {
					t.Fatal(err)
				}
				if got != tt.want {
					t.Errorf("hasTransactionToday(%s) = %v, want %v", userID, got, tt.want)
				}
			}
		})
	}
}

func reminderTestDocument(path string, fields map[string]string) *pb.Document {
	doc := &pb.Document{
		Name:       "projects/reminder-test/databases/(default)/documents/" + path,
		Fields:     map[string]*pb.Value{},
		CreateTime: timestamppb.New(time.Date(2026, 10, 16, 1, 0, 0, 0, time.UTC)),
		UpdateTime: timestamppb.New(time.Date(2026, 10, 16, 1, 0, 0, 0, time.UTC)),
	}
	for key, value := range fields {
		doc.Fields[key] = &pb.Value{ValueType: &pb.Value_StringValue{StringValue: value}}
	}
	return doc
}

// Serve real Firestore client queries over an in-memory connection, with no
// credentials or production reads. Only direct collection scans and equality
// filters used by the daily check are needed for these fixtures.
type reminderFirestoreServer struct {
	pb.UnimplementedFirestoreServer
	docs []*pb.Document
}

func (s *reminderFirestoreServer) RunQuery(req *pb.RunQueryRequest, stream pb.Firestore_RunQueryServer) error {
	query := req.GetStructuredQuery()
	prefix := req.GetParent() + "/" + query.GetFrom()[0].GetCollectionId() + "/"
	for _, doc := range s.docs {
		if !strings.HasPrefix(doc.Name, prefix) || strings.Contains(strings.TrimPrefix(doc.Name, prefix), "/") {
			continue
		}
		if !reminderFilterMatches(doc, query.GetWhere()) {
			continue
		}
		if err := stream.Send(&pb.RunQueryResponse{Document: doc, ReadTime: doc.UpdateTime}); err != nil {
			return err
		}
	}
	return nil
}

func reminderFilterMatches(doc *pb.Document, filter *pb.StructuredQuery_Filter) bool {
	if filter == nil {
		return true
	}
	if composite := filter.GetCompositeFilter(); composite != nil {
		for _, child := range composite.GetFilters() {
			if !reminderFilterMatches(doc, child) {
				return false
			}
		}
		return true
	}
	field := filter.GetFieldFilter()
	if field == nil || field.GetOp() != pb.StructuredQuery_FieldFilter_EQUAL {
		return false
	}
	value, exists := doc.Fields[field.GetField().GetFieldPath()]
	return exists && value.GetStringValue() == field.GetValue().GetStringValue()
}

func reminderTestClient(t *testing.T, docs []*pb.Document) *firestore.Client {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	pb.RegisterFirestoreServer(server, &reminderFirestoreServer{docs: docs})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	t.Cleanup(func() { _ = listener.Close() })
	conn, err := grpc.NewClient("passthrough:///reminder-test",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := firestore.NewClient(context.Background(), "reminder-test", option.WithGRPCConn(conn), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}
