// Package fakegoogle is a small in-memory imitation of the parts of the Google
// Chat web protocol which the bridge uses, for tests without a Google account.
// It shows that the bridge is consistent with its own understanding of the
// protocol, not that Google behaves this way.
package fakegoogle

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	pb "google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow"
	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

const (
	SelfID  = "100000000000000000001"
	OtherID = "100000000000000000002"
	DMID    = "fakedm"
	SpaceID = "fakespace"
)

// Cookies are the only values the server accepts.
var Cookies = gchatmeow.Cookies{SSID: "fake-ssid", SID: "fake-sid", OSID: "fake-osid", HSID: "fake-hsid"}

// Request is a request the server received.
type Request struct {
	Endpoint string
	Message  pb.Message
}

// Server is the fake. It implements http.Handler.
type Server struct {
	mu       sync.Mutex
	messages map[string][]*proto.Message // by group ID
	requests []Request
	uploads  map[string][]byte
	events   [][]byte
	notify   chan struct{}
	revision int64
	counter  int
}

func New() *Server {
	s := &Server{
		messages: map[string][]*proto.Message{},
		uploads:  map[string][]byte{},
		notify:   make(chan struct{}),
		revision: time.Now().UnixMicro(),
	}
	s.messages[DMID] = []*proto.Message{s.newMessage(dmGroup(), "", OtherID, "Hello from the fake DM")}
	return s
}

func dmGroup() *proto.GroupId {
	return &proto.GroupId{Id: &proto.GroupId_DmId{DmId: &proto.DmId{DmId: pb.String(DMID)}}}
}

func spaceGroup() *proto.GroupId {
	return &proto.GroupId{Id: &proto.GroupId_SpaceId{SpaceId: &proto.SpaceId{SpaceId: pb.String(SpaceID)}}}
}

func rawGroupID(group *proto.GroupId) string {
	if id := group.GetDmId().GetDmId(); id != "" {
		return id
	}
	return group.GetSpaceId().GetSpaceId()
}

func userID(id string) *proto.UserId {
	return &proto.UserId{Id: pb.String(id), Type: proto.UserType_HUMAN.Enum()}
}

// newMessage must be called with the lock held.
func (s *Server) newMessage(group *proto.GroupId, topic, sender, text string) *proto.Message {
	s.counter++
	id := fmt.Sprintf("msg%d", s.counter)
	if topic == "" {
		topic = id
	}
	return &proto.Message{
		Id: &proto.MessageId{
			ParentId: &proto.MessageParentId{Parent: &proto.MessageParentId_TopicId{
				TopicId: &proto.TopicId{GroupId: group, TopicId: &topic},
			}},
			MessageId: &id,
		},
		Creator:     &proto.User{UserId: userID(sender)},
		CreateTime:  pb.Int64(time.Now().UnixMicro()),
		TextBody:    &text,
		MessageType: proto.Message_USER_MESSAGE.Enum(),
	}
}

// Requests returns the API requests made to an endpoint.
func (s *Server) Requests(endpoint string) (found []pb.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, req := range s.requests {
		if req.Endpoint == endpoint {
			found = append(found, req.Message)
		}
	}
	return
}

// Push sends an event to connected event channels.
func (s *Server) Push(group *proto.GroupId, body *proto.Event_EventBody) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.push(group, body)
}

func (s *Server) push(group *proto.GroupId, body *proto.Event_EventBody) {
	s.revision++
	data, err := gchatmeow.EncodePBLite(&proto.StreamEventsResponse{Event: &proto.Event{
		GroupId:      group,
		Type:         body.EventType,
		Body:         body,
		RevisionType: &proto.Event_GroupRevision{GroupRevision: &proto.WriteRevision{Timestamp: pb.Int64(s.revision)}},
	}})
	if err != nil {
		panic(err)
	}
	s.events = append(s.events, data)
	close(s.notify)
	s.notify = make(chan struct{})
}

func (s *Server) pushMessage(msg *proto.Message, typ proto.Event_EventType) {
	group := msg.GetId().GetParentId().GetTopicId().GetGroupId()
	s.push(group, &proto.Event_EventBody{
		EventType: typ.Enum(),
		Type:      &proto.Event_EventBody_MessagePosted{MessagePosted: &proto.MessageEvent{Message: msg}},
	})
}

// Receive adds a message from the other user and pushes it.
func (s *Server) Receive(text string) *proto.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	msg := s.newMessage(dmGroup(), "", OtherID, text)
	s.messages[DMID] = append(s.messages[DMID], msg)
	s.pushMessage(msg, proto.Event_MESSAGE_POSTED)
	return msg
}

func chunk(data string) string {
	return strconv.Itoa(len(utf16.Encode([]rune(data)))) + "\n" + data
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	for _, name := range gchatmeow.CookieNames {
		if !gchatmeow.CookieIsRequired(name) {
			continue
		}
		cookie, err := r.Cookie(name)
		if err != nil || cookie.Value != Cookies.Get(name) {
			if r.URL.Path == "/u/0/mole/world" {
				writeWIZ(w, "AccountsSignInUi", "")
			} else {
				w.WriteHeader(http.StatusUnauthorized)
			}
			return
		}
	}
	switch {
	case r.URL.Path == "/u/0/mole/world":
		writeWIZ(w, "DynamiteWebUi", "fake-xsrf-token")
	case r.URL.Path == "/u/0/webchannel/register":
		http.SetCookie(w, &http.Cookie{Name: "COMPASS", Value: "dynamite-ui=fake", Path: "/", Secure: true})
	case r.URL.Path == "/u/0/webchannel/events":
		s.serveChannel(w, r)
	case strings.HasPrefix(r.URL.Path, "/u/0/api/"):
		s.serveAPI(w, r, strings.TrimPrefix(r.URL.Path, "/u/0/api/"))
	case r.URL.Path == "/uploads":
		s.serveUpload(w, r)
	case r.URL.Path == "/api/get_attachment_url":
		s.mu.Lock()
		data, ok := s.uploads[r.URL.Query().Get("attachment_token")]
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", http.DetectContentType(data))
		_, _ = w.Write(data)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func writeWIZ(w http.ResponseWriter, app, token string) {
	data, _ := json.Marshal(map[string]string{"qwAQke": app, "SMqcke": token})
	_, _ = fmt.Fprintf(w, "<script>window.WIZ_global_data = %s;</script>", data)
}

func (s *Server) serveChannel(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost || r.URL.Query().Get("TYPE") == "xmlhttp" && r.URL.Query().Get("CI") == "0" && r.URL.Query().Get("zx") != "" && r.URL.Query().Get("RID") == "rpc" && r.Header.Get("Referer") == "" {
		return
	}
	if r.URL.Query().Get("SID") == "null" {
		w.Header().Set("X-HTTP-Initial-Response", `[[0,["c","fakesid","",8,12]]]`)
	}
	flusher := w.(http.Flusher)
	aid, _ := strconv.Atoi(r.URL.Query().Get("AID"))
	s.mu.Lock()
	sent := len(s.events)
	if aid > 0 {
		// Array IDs after the first noop are event indexes.
		sent = min(sent, aid-1)
	}
	s.mu.Unlock()
	_, _ = io.WriteString(w, chunk(fmt.Sprintf(`[[%d,["noop"]]]`, sent+1)))
	flusher.Flush()
	deadline := time.After(25 * time.Second)
	for {
		s.mu.Lock()
		pending, notify := s.events[sent:], s.notify
		s.mu.Unlock()
		for _, data := range pending {
			sent++
			_, _ = io.WriteString(w, chunk(fmt.Sprintf(`[[%d,[%s]]]`, sent+1, data)))
		}
		flusher.Flush()
		select {
		case <-notify:
		case <-r.Context().Done():
			return
		case <-deadline:
			return
		}
	}
}

func (s *Server) serveUpload(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Header.Get("X-Goog-Upload-Command") == "start" {
		w.Header().Set("X-Goog-Upload-URL", "https://chat.google.com/uploads?name="+r.Header.Get("X-Goog-Upload-File-Name"))
		return
	}
	data, _ := io.ReadAll(r.Body)
	s.counter++
	token := fmt.Sprintf("upload%d", s.counter)
	s.uploads[token] = data
	encoded, _ := pb.Marshal(&proto.UploadMetadata{
		Payload:     &proto.UploadMetadata_AttachmentToken{AttachmentToken: token},
		ContentName: pb.String(r.URL.Query().Get("name")),
		ContentType: pb.String(http.DetectContentType(data)),
	})
	_, _ = io.WriteString(w, base64.StdEncoding.EncodeToString(encoded))
}

func user(id string) *proto.User {
	name := map[string]string{SelfID: "Fake Self", OtherID: "Fake Friend"}[id]
	if name == "" {
		return nil
	}
	return &proto.User{
		UserId: userID(id),
		Name:   &name,
		Email:  pb.String(strings.ToLower(strings.ReplaceAll(name, " ", ".")) + "@example.com"),
	}
}

func (s *Server) find(id *proto.MessageId) *proto.Message {
	for _, msg := range s.messages[rawGroupID(id.GetParentId().GetTopicId().GetGroupId())] {
		if msg.GetId().GetMessageId() == id.GetMessageId() {
			return msg
		}
	}
	return nil
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, endpoint string) {
	if r.Header.Get("X-Framework-Xsrf-Token") != "fake-xsrf-token" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	var response pb.Message
	decode := func(req pb.Message) bool {
		if err := pb.Unmarshal(body, req); err != nil {
			return false
		}
		s.requests = append(s.requests, Request{endpoint, req})
		return true
	}
	switch endpoint {
	case "get_self_user_status":
		decode(&proto.GetSelfUserStatusRequest{})
		response = &proto.GetSelfUserStatusResponse{UserStatus: &proto.UserStatus{UserId: userID(SelfID)}}
	case "get_members":
		req := &proto.GetMembersRequest{}
		decode(req)
		resp := &proto.GetMembersResponse{}
		for _, member := range req.MemberIds {
			if u := user(member.GetUserId().GetId()); u != nil {
				resp.Members = append(resp.Members, &proto.Member{Profile: &proto.Member_User{User: u}})
			}
		}
		response = resp
	case "paginated_world":
		decode(&proto.PaginatedWorldRequest{})
		item := func(group *proto.GroupId) *proto.WorldItemLite {
			return &proto.WorldItemLite{
				GroupId:       group,
				GroupRevision: &proto.ReadRevision{Timestamp: pb.Int64(s.revision)},
				SortTimestamp: pb.Int64(s.revision),
				ReadState:     &proto.GroupReadState{MembershipState: proto.MembershipState_MEMBER_JOINED.Enum()},
			}
		}
		dm := item(dmGroup())
		dm.DmMembers = &proto.WorldItemLite_DmMembers{Members: []*proto.UserId{userID(SelfID), userID(OtherID)}}
		space := item(spaceGroup())
		space.RoomName = pb.String("Fake space")
		response = &proto.PaginatedWorldResponse{WorldItems: []*proto.WorldItemLite{dm, space}}
	case "get_group":
		req := &proto.GetGroupRequest{}
		decode(req)
		group := &proto.Group{GroupId: req.GroupId}
		if rawGroupID(req.GroupId) == SpaceID {
			group.Name = pb.String("Fake space")
			group.FlatThreadsEnabled = pb.Bool(true)
		}
		resp := &proto.GetGroupResponse{Group: group}
		for _, id := range []string{SelfID, OtherID} {
			resp.Memberships = append(resp.Memberships, &proto.Membership{
				Id:              &proto.MembershipId{MemberId: &proto.MemberId{Id: &proto.MemberId_UserId{UserId: userID(id)}}},
				MembershipState: proto.MembershipState_MEMBER_JOINED.Enum(),
			})
		}
		response = resp
	case "list_topics":
		req := &proto.ListTopicsRequest{}
		decode(req)
		resp := &proto.ListTopicsResponse{}
		for _, msg := range s.messages[rawGroupID(req.GroupId)] {
			resp.Topics = append(resp.Topics, &proto.Topic{
				Id:             msg.GetId().GetParentId().GetTopicId(),
				CreateTimeUsec: msg.CreateTime,
				Replies:        []*proto.Message{msg},
			})
		}
		response = resp
	case "list_messages":
		decode(&proto.ListMessagesRequest{})
		response = &proto.ListMessagesResponse{}
	case "catch_up_group":
		decode(&proto.CatchUpGroupRequest{})
		response = &proto.CatchUpResponse{Status: proto.CatchUpResponse_COMPLETED.Enum()}
	case "create_topic":
		req := &proto.CreateTopicRequest{}
		decode(req)
		msg := s.newMessage(req.GroupId, "", SelfID, req.GetTextBody())
		msg.LocalId, msg.Annotations = req.LocalId, req.Annotations
		id := rawGroupID(req.GroupId)
		s.messages[id] = append(s.messages[id], msg)
		response = &proto.CreateTopicResponse{Topic: &proto.Topic{
			Id:             &proto.TopicId{GroupId: req.GroupId, TopicId: msg.Id.MessageId},
			CreateTimeUsec: msg.CreateTime,
			Replies:        []*proto.Message{msg},
		}}
		s.pushMessage(msg, proto.Event_MESSAGE_POSTED)
	case "create_message":
		req := &proto.CreateMessageRequest{}
		decode(req)
		topic := req.GetParentId().GetTopicId()
		msg := s.newMessage(topic.GetGroupId(), topic.GetTopicId(), SelfID, req.GetTextBody())
		msg.LocalId, msg.Annotations = req.LocalId, req.Annotations
		id := rawGroupID(topic.GetGroupId())
		s.messages[id] = append(s.messages[id], msg)
		response = &proto.CreateMessageResponse{Message: msg}
		s.pushMessage(msg, proto.Event_MESSAGE_POSTED)
	case "edit_message":
		req := &proto.EditMessageRequest{}
		decode(req)
		msg := s.find(req.MessageId)
		if msg == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		msg.TextBody, msg.Annotations = req.TextBody, req.Annotations
		msg.LastEditTime = pb.Int64(time.Now().UnixMicro())
		response = &proto.EditMessageResponse{Message: msg}
		s.pushMessage(msg, proto.Event_MESSAGE_UPDATED)
	case "delete_message":
		decode(&proto.DeleteMessageRequest{})
		response = &proto.DeleteMessageResponse{}
	case "update_reaction":
		decode(&proto.UpdateReactionRequest{})
		response = &proto.UpdateReactionResponse{}
	case "set_typing_state":
		decode(&proto.SetTypingStateRequest{})
		response = &proto.SetTypingStateResponse{}
	case "mark_group_readstate":
		decode(&proto.MarkGroupReadstateRequest{})
		response = &proto.MarkGroupReadstateResponse{}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	data, err := pb.Marshal(response)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(data)
}
