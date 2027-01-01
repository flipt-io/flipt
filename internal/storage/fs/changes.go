package fs

import (
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"

	"go.flipt.io/flipt/internal/server/environments"
)

type Verb string

const (
	VerbCreate = Verb("create")
	VerbUpdate = Verb("update")
	VerbDelete = Verb("delete")
)

type Change struct {
	Verb     Verb
	Resource Resource
	// Value is the resource as written by the change, e.g. the *flipt.core.Flag
	// whose enabled state a commit message template may want to describe. It is
	// nil for deletes and unreadable payloads.
	Value proto.Message
}

func (c Change) String() string {
	return fmt.Sprintf("%s %s", c.Verb, c.Resource)
}

type Resource struct {
	Type      environments.ResourceType
	Namespace string
	Key       string
}

func (r Resource) String() string {
	if r.Namespace == "" {
		return fmt.Sprintf("%s %s", strings.ToLower(r.Type.Name), r.Key)
	}

	return fmt.Sprintf("%s %s/%s", strings.ToLower(r.Type.Name), r.Namespace, r.Key)
}
