package gchatmeow

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	pb "google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

const (
	uploadURL = "https://chat.google.com/uploads"
	// API key of the web client.
	apiKey = "AIzaSyD7InnYR3VKdb4j2rMUEbTCIr2VyEazl6k"
)

func (c *Client) call(ctx context.Context, endpoint string, request, response pb.Message) error {
	c.mu.Lock()
	stale := c.xsrfToken != "" && time.Since(c.tokenFetched) > tokenLifetime
	c.requestID++
	requestID := c.requestID
	c.mu.Unlock()
	if stale {
		if err := c.RefreshTokens(ctx); err != nil {
			return err
		}
	}
	c.mu.Lock()
	token := c.xsrfToken
	c.mu.Unlock()

	data, err := pb.Marshal(request)
	if err != nil {
		return fmt.Errorf("failed to marshal %s request: %w", endpoint, err)
	}
	headers := http.Header{
		"Content-Type":                         {"application/x-protobuf"},
		"X-Goog-Encode-Response-If-Executable": {"base64"},
	}
	if token != "" {
		headers.Set("X-Framework-Xsrf-Token", token)
	}
	res, err := c.session.fetch(ctx, requestTimeout, http.MethodPost, baseURL+"/api/"+endpoint, url.Values{
		"c":   {strconv.FormatInt(requestID, 10)},
		"rt":  {"b"},
		"alt": {"proto"},
		"key": {apiKey},
	}, headers, data)
	if err != nil {
		return fmt.Errorf("%s request failed: %w", endpoint, err)
	}
	if err = pb.Unmarshal(res.Body, response); err != nil {
		return fmt.Errorf("failed to decode %s response: %w", endpoint, err)
	}
	return nil
}

func (c *Client) GetSelfUserStatus(ctx context.Context) (*proto.GetSelfUserStatusResponse, error) {
	resp := &proto.GetSelfUserStatusResponse{}
	return resp, c.call(ctx, "get_self_user_status", &proto.GetSelfUserStatusRequest{RequestHeader: c.requestHeader()}, resp)
}

// GetMembers returns the users with the given IDs.
func (c *Client) GetMembers(ctx context.Context, ids ...string) ([]*proto.User, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	req := &proto.GetMembersRequest{RequestHeader: c.requestHeader()}
	for _, id := range ids {
		req.MemberIds = append(req.MemberIds, &proto.MemberId{Id: &proto.MemberId_UserId{UserId: &proto.UserId{Id: pb.String(id)}}})
	}
	resp := &proto.GetMembersResponse{}
	if err := c.call(ctx, "get_members", req, resp); err != nil {
		return nil, err
	}
	users := make([]*proto.User, 0, len(resp.Members))
	for _, member := range resp.Members {
		if user := member.GetUser(); user.GetUserId().GetId() != "" {
			users = append(users, user)
		}
	}
	return users, nil
}

// PaginatedWorld lists the user's chats. A positive limit asks for only that many.
func (c *Client) PaginatedWorld(ctx context.Context, limit int) (*proto.PaginatedWorldResponse, error) {
	req := &proto.PaginatedWorldRequest{
		RequestHeader:       c.requestHeader(),
		FetchFromUserSpaces: pb.Bool(true),
		FetchOptions:        []proto.PaginatedWorldRequest_FetchOptions{proto.PaginatedWorldRequest_EXCLUDE_GROUP_LITE},
	}
	if limit > 0 {
		req.WorldSectionRequests = []*proto.WorldSectionRequest{{PageSize: pb.Int32(int32(limit))}}
	}
	resp := &proto.PaginatedWorldResponse{}
	return resp, c.call(ctx, "paginated_world", req, resp)
}

func (c *Client) GetGroup(ctx context.Context, groupID *proto.GroupId) (*proto.GetGroupResponse, error) {
	resp := &proto.GetGroupResponse{}
	return resp, c.call(ctx, "get_group", &proto.GetGroupRequest{
		RequestHeader: c.requestHeader(),
		GroupId:       groupID,
		FetchOptions: []proto.GetGroupRequest_FetchOptions{
			proto.GetGroupRequest_MEMBERS,
			proto.GetGroupRequest_INCLUDE_DYNAMIC_GROUP_NAME,
		},
	}, resp)
}

func (c *Client) ListTopics(ctx context.Context, groupID *proto.GroupId, count int) (*proto.ListTopicsResponse, error) {
	resp := &proto.ListTopicsResponse{}
	return resp, c.call(ctx, "list_topics", &proto.ListTopicsRequest{
		RequestHeader:     c.requestHeader(),
		GroupId:           groupID,
		PageSizeForTopics: pb.Int32(int32(count)),
	}, resp)
}

func (c *Client) ListMessages(ctx context.Context, topicID *proto.TopicId, count int) (*proto.ListMessagesResponse, error) {
	resp := &proto.ListMessagesResponse{}
	return resp, c.call(ctx, "list_messages", &proto.ListMessagesRequest{
		RequestHeader: c.requestHeader(),
		ParentId:      &proto.MessageParentId{Parent: &proto.MessageParentId_TopicId{TopicId: topicID}},
		PageSize:      pb.Int32(int32(count)),
	}, resp)
}

func (c *Client) CatchUpGroup(ctx context.Context, groupID *proto.GroupId, from, to int64, pageSize, cutoff int) (*proto.CatchUpResponse, error) {
	resp := &proto.CatchUpResponse{}
	return resp, c.call(ctx, "catch_up_group", &proto.CatchUpGroupRequest{
		RequestHeader: c.requestHeader(),
		GroupId:       groupID,
		Range: &proto.CatchUpRange{
			FromRevisionTimestamp: pb.Int64(from),
			ToRevisionTimestamp:   pb.Int64(to),
		},
		PageSize:   pb.Int32(int32(pageSize)),
		CutoffSize: pb.Int32(int32(cutoff)),
	}, resp)
}

// CreateTopic sends a message which isn't a thread reply.
func (c *Client) CreateTopic(ctx context.Context, req *proto.CreateTopicRequest) (*proto.CreateTopicResponse, error) {
	req.RequestHeader = c.requestHeader()
	resp := &proto.CreateTopicResponse{}
	return resp, c.call(ctx, "create_topic", req, resp)
}

// CreateMessage sends a thread reply.
func (c *Client) CreateMessage(ctx context.Context, req *proto.CreateMessageRequest) (*proto.CreateMessageResponse, error) {
	req.RequestHeader = c.requestHeader()
	resp := &proto.CreateMessageResponse{}
	return resp, c.call(ctx, "create_message", req, resp)
}

func (c *Client) EditMessage(ctx context.Context, req *proto.EditMessageRequest) (*proto.EditMessageResponse, error) {
	req.RequestHeader = c.requestHeader()
	resp := &proto.EditMessageResponse{}
	return resp, c.call(ctx, "edit_message", req, resp)
}

func (c *Client) DeleteMessage(ctx context.Context, messageID *proto.MessageId) error {
	return c.call(ctx, "delete_message", &proto.DeleteMessageRequest{
		RequestHeader: c.requestHeader(),
		MessageId:     messageID,
	}, &proto.DeleteMessageResponse{})
}

func (c *Client) UpdateReaction(ctx context.Context, messageID *proto.MessageId, emoji string, add bool) error {
	typ := proto.UpdateReactionRequest_ADD
	if !add {
		typ = proto.UpdateReactionRequest_REMOVE
	}
	return c.call(ctx, "update_reaction", &proto.UpdateReactionRequest{
		RequestHeader: c.requestHeader(),
		MessageId:     messageID,
		Emoji:         &proto.Emoji{Content: &proto.Emoji_Unicode{Unicode: emoji}},
		Type:          typ.Enum(),
	}, &proto.UpdateReactionResponse{})
}

func (c *Client) SetTyping(ctx context.Context, typingContext *proto.TypingContext, typing bool) error {
	state := proto.TypingState_STOPPED
	if typing {
		state = proto.TypingState_TYPING
	}
	return c.call(ctx, "set_typing_state", &proto.SetTypingStateRequest{
		RequestHeader: c.requestHeader(),
		State:         state.Enum(),
		Context:       typingContext,
	}, &proto.SetTypingStateResponse{})
}

// MarkRead marks the chat read up to the given time in microseconds.
func (c *Client) MarkRead(ctx context.Context, groupID *proto.GroupId, readTime int64) error {
	return c.call(ctx, "mark_group_readstate", &proto.MarkGroupReadstateRequest{
		RequestHeader: c.requestHeader(),
		Id:            groupID,
		LastReadTime:  pb.Int64(readTime),
	}, &proto.MarkGroupReadstateResponse{})
}

// UploadFile uploads an attachment for the chat with the given (unprefixed) ID.
func (c *Client) UploadFile(ctx context.Context, data []byte, groupID, fileName, mimeType string) (*proto.UploadMetadata, error) {
	params := url.Values{"alt": {""}, "key": {apiKey}}
	start := url.Values{"alt": {""}, "key": {apiKey}, "group_id": {groupID}}
	res, err := c.session.fetch(ctx, requestTimeout, http.MethodPost, uploadURL, start, http.Header{
		"X-Goog-Upload-Protocol":       {"resumable"},
		"X-Goog-Upload-Command":        {"start"},
		"X-Goog-Upload-Content-Length": {strconv.Itoa(len(data))},
		"X-Goog-Upload-Content-Type":   {mimeType},
		"X-Goog-Upload-File-Name":      {fileName},
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to start upload: %w", err)
	}
	target := res.Header.Get("X-Goog-Upload-Url")
	if target == "" {
		return nil, errors.New("failed to start upload: no upload URL in response")
	}
	res, err = c.session.fetch(ctx, 10*time.Minute, http.MethodPut, target, params, http.Header{
		"X-Goog-Upload-Command":  {"upload, finalize"},
		"X-Goog-Upload-Protocol": {"resumable"},
		"X-Goog-Upload-Offset":   {"0"},
	}, data)
	if err != nil {
		return nil, fmt.Errorf("failed to upload file: %w", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(string(res.Body))
	if err != nil {
		return nil, fmt.Errorf("invalid upload response: %w", err)
	}
	metadata := &proto.UploadMetadata{}
	if err = pb.Unmarshal(decoded, metadata); err != nil {
		return nil, fmt.Errorf("invalid upload metadata: %w", err)
	}
	return metadata, nil
}
