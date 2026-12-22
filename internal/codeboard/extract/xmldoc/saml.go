package xmldoc

import (
	"encoding/xml"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// SAML 2.0 metadata namespaces.
const (
	nsMetadata = "urn:oasis:names:tc:SAML:2.0:metadata"
	nsMDUI     = "urn:oasis:names:tc:SAML:metadata:ui"
)

// samlEndpoints are the metadata elements that name a URL the entity
// serves.
var samlEndpoints = map[string]bool{"SingleSignOnService": true, "SingleLogoutService": true,
	"AssertionConsumerService": true, "ArtifactResolutionService": true, "ManageNameIDService": true,
	"NameIDMappingService": true, "AttributeService": true, "AssertionIDRequestService": true,
	"AuthnQueryService": true, "AuthzService": true}

// samlRoles name the entity's role descriptors.
var samlRoles = map[string]string{"IDPSSODescriptor": "IdP", "SPSSODescriptor": "SP",
	"AttributeAuthorityDescriptor": "AttributeAuthority", "AuthnAuthorityDescriptor": "AuthnAuthority",
	"PDPDescriptor": "PDP"}

// isSAMLMetadata reports SAML 2.0 metadata: an EntityDescriptor or
// EntitiesDescriptor root.
func isSAMLMetadata(src []byte) bool {
	name, ok := root(src)
	return ok && name.Space == nsMetadata && (name.Local == "EntityDescriptor" || name.Local == "EntitiesDescriptor")
}

// root is the name of a document's root element.
func root(src []byte) (xml.Name, bool) {
	dec := newDecoder(src)
	for range 32 {
		tok, err := dec.Token()
		if err != nil {
			return xml.Name{}, false
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name, true
		}
	}
	return xml.Name{}, false
}

// samlMethod is the HTTP method a binding receives requests with.
func samlMethod(binding string) string {
	switch {
	case strings.HasSuffix(binding, ":HTTP-Redirect"), strings.HasSuffix(binding, ":HTTP-Artifact"):
		return "GET"
	default: // HTTP-POST, POST-SimpleSign, SOAP, PAOS
		return "POST"
	}
}

// saml reads SAML 2.0 metadata: a saml_entity per EntityDescriptor, with
// its roles as signature and its display name as summary, and an endpoint
// per service URL, which references the route serving its path.
// Certificates (KeyDescriptor) are not read.
func (d *doc) saml(src []byte) {
	d.lang("saml")
	dec := newDecoder(src)
	type entity struct {
		key, display, org string
		roles             []string
		count             map[string]int
	}
	var cur *entity
	var text strings.Builder
	capture := ""
	finish := func() {
		if cur == nil {
			return
		}
		for i := range d.nodes {
			if d.nodes[i].Key != cur.key {
				continue
			}
			d.nodes[i].Signature = strings.Join(cur.roles, ", ")
			if cur.display != "" {
				d.nodes[i].Summary = clip(cur.display, 2000)
			} else {
				d.nodes[i].Summary = clip(cur.org, 2000)
			}
		}
		cur = nil
	}
	for {
		line, _ := dec.InputPos()
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Space == nsMetadata && t.Name.Local == "EntityDescriptor":
				finish()
				id := attr(t, "entityID")
				if id == "" {
					continue
				}
				key := d.rel + "::" + id
				n := nodeOf(key, "saml_entity", clip(id, 1000), line)
				n.QualifiedName = id
				if d.node(n, d.rel) {
					cur = &entity{key: key, count: map[string]int{}}
				}
			case cur == nil:
			case t.Name.Space == nsMetadata && samlRoles[t.Name.Local] != "":
				cur.roles = append(cur.roles, samlRoles[t.Name.Local])
			case t.Name.Space == nsMetadata && samlEndpoints[t.Name.Local]:
				d.samlEndpoint(cur.key, t, line, cur.count)
			case t.Name.Space == nsMDUI && t.Name.Local == "DisplayName" && cur.display == "":
				capture, text = "display", strings.Builder{}
			case t.Name.Space == nsMetadata && t.Name.Local == "OrganizationDisplayName" && cur.org == "":
				capture, text = "org", strings.Builder{}
			}
		case xml.CharData:
			if capture != "" {
				text.Write(t)
			}
		case xml.EndElement:
			switch {
			case capture != "" && cur != nil:
				s := strings.Join(strings.Fields(text.String()), " ")
				if capture == "display" {
					cur.display = s
				} else {
					cur.org = s
				}
				capture = ""
			case t.Name.Space == nsMetadata && t.Name.Local == "EntityDescriptor":
				finish()
			}
		}
	}
	finish()
}

// samlEndpoint records one service URL and the route serving its path.
func (d *doc) samlEndpoint(entityKey string, t xml.StartElement, line int, count map[string]int) {
	loc := attr(t, "Location")
	binding := attr(t, "Binding")
	if loc == "" {
		return
	}
	idx := attr(t, "index")
	if idx == "" {
		idx = strconv.Itoa(count[t.Name.Local])
	}
	count[t.Name.Local]++
	key := entityKey + "/" + t.Name.Local + "/" + idx
	short := binding[strings.LastIndex(binding, ":")+1:]
	n := nodeOf(key, "endpoint", t.Name.Local, line)
	n.Signature = clip(strings.TrimSpace(short+" "+loc), 400)
	if !d.node(n, entityKey) {
		return
	}
	u, err := url.Parse(loc)
	if err != nil || u.Path == "" || !strings.HasPrefix(u.Path, "/") {
		return
	}
	d.refs = append(d.refs, extract.Ref{Src: key, Kind: "references", Line: line,
		Route: samlMethod(binding) + " " + path.Clean(u.Path)})
}
