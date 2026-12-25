package output

import (
	"bytes"
	"encoding/json"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// protoJSON is the proto-JSON of msg, plus the amounts of zero and the switches that are off, which
// proto-JSON leaves out: a script that watches a wallet has to read "0" when it is empty, not
// nothing. Every other unset field stays out.
func protoJSON(msg proto.Message) ([]byte, error) {
	all, err := protojson.MarshalOptions{EmitDefaultValues: true}.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return dropUnset(all, msg.ProtoReflect())
}

// member is one entry of a JSON object, in the order the object has them.
type member struct {
	key   string
	value json.RawMessage
}

func dropUnset(object []byte, m protoreflect.Message) ([]byte, error) {
	members, err := membersOf(object)
	if err != nil {
		return nil, err
	}
	fields := m.Descriptor().Fields()
	kept := members[:0]
	for _, entry := range members {
		fd := fields.ByJSONName(entry.key)
		if fd == nil {
			kept = append(kept, entry) // a well-known type with a form of its own
			continue
		}
		if !m.Has(fd) {
			if zeroMatters(fd) {
				kept = append(kept, entry)
			}
			continue
		}
		if entry.value, err = dropUnsetIn(entry.value, fd, m.Get(fd)); err != nil {
			return nil, err
		}
		kept = append(kept, entry)
	}
	return objectOf(kept)
}

// dropUnsetIn does the same for the messages inside one field.
func dropUnsetIn(raw json.RawMessage, fd protoreflect.FieldDescriptor, v protoreflect.Value) (json.RawMessage, error) {
	switch {
	case fd.IsMap():
		if fd.MapValue().Kind() != protoreflect.MessageKind || wellKnown(fd.MapValue().Message()) {
			return raw, nil
		}
		members, err := membersOf(raw)
		if err != nil {
			return nil, err
		}
		byKey := map[string]protoreflect.Message{}
		v.Map().Range(func(k protoreflect.MapKey, item protoreflect.Value) bool {
			byKey[k.String()] = item.Message()
			return true
		})
		for i := range members {
			if members[i].value, err = dropUnset(members[i].value, byKey[members[i].key]); err != nil {
				return nil, err
			}
		}
		return objectOf(members)
	case fd.Kind() != protoreflect.MessageKind || wellKnown(fd.Message()):
		return raw, nil
	case fd.IsList():
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		for i := range items {
			item, err := dropUnset(items[i], v.List().Get(i).Message())
			if err != nil {
				return nil, err
			}
			items[i] = item
		}
		return encode(items)
	}
	return dropUnset(raw, v.Message())
}

func wellKnown(desc protoreflect.MessageDescriptor) bool {
	return desc.ParentFile().Package() == "google.protobuf"
}

func membersOf(object []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(object))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var members []member
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		entry := member{key: key.(string)}
		if err := dec.Decode(&entry.value); err != nil {
			return nil, err
		}
		members = append(members, entry)
	}
	return members, nil
}

func objectOf(members []member) ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, entry := range members {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := encode(entry.key)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(entry.value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// encode is json.Marshal without the escapes for web pages: an address with an & stays readable.
func encode(value any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
