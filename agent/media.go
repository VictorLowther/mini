package agent

import (
	"fmt"

	"github.com/VictorLowther/mini/model"
)

// AttachImages loads image paths the human supplied through the window and
// queues them on one user turn. It shares ProbeImage, the size cap and the
// session's media store with the read tool: a human attachment and a tool
// attachment are the same kind of thing to the model, and two loaders would
// be two places to disagree about what can be sent.
func (l *Loop) AttachImages(paths []string) ([]model.Media, error) {
	if !l.supportsImages() {
		return nil, fmt.Errorf("this model cannot see images; switch to a vision-capable model before attaching one")
	}
	var refs []model.Media
	for _, path := range paths {
		// The human's attach route must obey the same deny list as read, or
		// the read policy is decorative and the window becomes the bypass
		// bash is not yet covered by.
		if l.Paths != nil {
			if verdict, why := l.Paths.Check(path); verdict == model.PathDeny {
				return refs, fmt.Errorf("%s", why)
			}
		}
		mime, size, err := model.ProbeImage(path)
		if err != nil {
			return refs, fmt.Errorf("attach %s: %w", path, err)
		}
		if mime == "" {
			continue // not an image; the human can still describe it in text
		}
		if size > model.MaxImageBytes {
			return refs, fmt.Errorf("%s is %d bytes; the attach limit is %d", path, size, model.MaxImageBytes)
		}
		ref := model.Media{Path: path, Mime: mime, Bytes: size}
		if l.Sess != nil {
			ref, err = l.Sess.StoreMedia(path, mime, size)
			if err != nil {
				return refs, err
			}
		}
		refs = append(refs, ref)
	}
	return refs, nil
}
