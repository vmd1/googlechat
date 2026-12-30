package gchatmeow

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// pblite (also known as protojson) represents protobuf messages as JSON arrays
// where the position of a value is its field number. This is a port of the
// decoder in the Python bridge: it is deliberately permissive, ignoring unknown
// fields and values of an unexpected type, as Google adds fields all the time.

// DecodePBLite decodes a JSON pblite array into msg.
func DecodePBLite(data []byte, msg proto.Message) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	list, ok := value.([]any)
	if !ok {
		return fmt.Errorf("expected a pblite array, got %T", value)
	}
	decodeList(msg.ProtoReflect(), list)
	return nil
}

func decodeList(msg protoreflect.Message, list []any) {
	var extra map[string]any
	if len(list) > 0 {
		if last, ok := list[len(list)-1].(map[string]any); ok {
			extra = last
			list = list[:len(list)-1]
		}
	}
	fields := msg.Descriptor().Fields()
	set := func(number int, value any) {
		if value == nil {
			return
		}
		field := fields.ByNumber(protoreflect.FieldNumber(number))
		if field == nil {
			return
		}
		if field.IsList() {
			items, ok := value.([]any)
			if !ok {
				return
			}
			out := msg.Mutable(field).List()
			for _, item := range items {
				if field.Kind() == protoreflect.MessageKind {
					itemList, ok := item.([]any)
					if !ok {
						continue
					}
					element := out.NewElement()
					decodeList(element.Message(), itemList)
					out.Append(element)
				} else if decoded, ok := decodeScalar(field, item); ok {
					out.Append(decoded)
				}
			}
		} else if field.Kind() == protoreflect.MessageKind {
			if nested, ok := value.([]any); ok {
				decodeList(msg.Mutable(field).Message(), nested)
			}
		} else if decoded, ok := decodeScalar(field, value); ok {
			msg.Set(field, decoded)
		}
	}
	for i, value := range list {
		set(i+1, value)
	}
	for key, value := range extra {
		if number, err := strconv.Atoi(key); err == nil {
			set(number, value)
		}
	}
}

func decodeScalar(field protoreflect.FieldDescriptor, value any) (protoreflect.Value, bool) {
	number := func() (float64, bool) {
		switch v := value.(type) {
		case float64:
			return v, true
		case bool:
			if v {
				return 1, true
			}
			return 0, true
		}
		return 0, false
	}
	integer := func() (int64, bool) {
		if str, ok := value.(string); ok {
			parsed, err := strconv.ParseInt(str, 10, 64)
			return parsed, err == nil
		}
		f, ok := number()
		return int64(f), ok && f == math.Trunc(f)
	}
	switch field.Kind() {
	case protoreflect.StringKind:
		str, ok := value.(string)
		return protoreflect.ValueOfString(str), ok
	case protoreflect.BytesKind:
		str, ok := value.(string)
		if !ok {
			return protoreflect.Value{}, false
		}
		decoded, err := base64.StdEncoding.DecodeString(str)
		return protoreflect.ValueOfBytes(decoded), err == nil
	case protoreflect.BoolKind:
		f, ok := number()
		return protoreflect.ValueOfBool(f != 0), ok
	case protoreflect.EnumKind:
		i, ok := integer()
		if !ok || field.Enum().Values().ByNumber(protoreflect.EnumNumber(i)) == nil {
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfEnum(protoreflect.EnumNumber(i)), true
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		i, ok := integer()
		return protoreflect.ValueOfInt32(int32(i)), ok
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		i, ok := integer()
		return protoreflect.ValueOfInt64(i), ok
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		i, ok := integer()
		return protoreflect.ValueOfUint32(uint32(i)), ok && i >= 0
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		i, ok := integer()
		return protoreflect.ValueOfUint64(uint64(i)), ok && i >= 0
	case protoreflect.FloatKind:
		f, ok := number()
		return protoreflect.ValueOfFloat32(float32(f)), ok
	case protoreflect.DoubleKind:
		f, ok := number()
		return protoreflect.ValueOfFloat64(f), ok
	}
	return protoreflect.Value{}, false
}

// EncodePBLite encodes msg as a pblite array.
func EncodePBLite(msg proto.Message) ([]byte, error) {
	return json.Marshal(encodeList(msg.ProtoReflect()))
}

func encodeList(msg protoreflect.Message) []any {
	out := []any{}
	msg.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		var encoded any
		if field.IsList() {
			list := value.List()
			items := make([]any, list.Len())
			for i := range items {
				items[i] = encodeValue(field, list.Get(i))
			}
			encoded = items
		} else {
			encoded = encodeValue(field, value)
		}
		for len(out) < int(field.Number()) {
			out = append(out, nil)
		}
		out[field.Number()-1] = encoded
		return true
	})
	return out
}

func encodeValue(field protoreflect.FieldDescriptor, value protoreflect.Value) any {
	switch field.Kind() {
	case protoreflect.MessageKind:
		return encodeList(value.Message())
	case protoreflect.EnumKind:
		return int32(value.Enum())
	default:
		return value.Interface()
	}
}
