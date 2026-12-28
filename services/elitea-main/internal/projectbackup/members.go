package projectbackup

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The members category (issue 3920). A backup lists who holds a role in the
// project and which roles. A restore only ADDS people who already have an
// account on this installation; it never creates an account and never sends an
// invitation. The roles that a restore gives are limited by what the person who
// restores holds in the project, the rule of every other member change.

const (
	// MaxMembers is the most members one archive may carry.
	MaxMembers = 50000
	// MaxMembersBytes is the most members.json may hold.
	MaxMembersBytes = 64 << 20
)

// ErrMembersNotAllowed is a refusal of the members category: the person lacks the
// rights to read or to manage the members of the project.
var ErrMembersNotAllowed = errors.New("projectbackup: the person may not use the members category here")

// MemberRecord is one member in members.json. The person is named by the id and
// the e-mail address that the account had in the source installation.
type MemberRecord struct {
	User  string   `json:"user"`
	Email string   `json:"email"`
	Roles []string `json:"roles"`
	// DirectoryManaged says that the identity provider gave at least one of the
	// roles. A restore never changes such a member.
	DirectoryManaged bool `json:"directory_managed,omitempty"`
}

// MembersFile is members.json.
type MembersFile struct {
	Members []MemberRecord `json:"members"`
}

// Reasons of members that a restore does not add.
const (
	ReasonPersonNotFound = "person_not_found"
	ReasonPersonErased   = "person_erased"
	ReasonRoleAboveOwn   = "role_above_own"
	ReasonRoleNotFound   = "role_not_found"
	ReasonAlreadyMember  = "already_member"
	// ReasonPersonNotConfirmed is an account whose e-mail address nobody has
	// confirmed by a sign-in or through the directory: an address typed into an
	// invitation is only a claim, and a restore never trusts it.
	ReasonPersonNotConfirmed = "person_not_confirmed"
)

// MembersOutcome is what a restore of members did, or, for a preview, would do.
type MembersOutcome struct {
	Added   int
	Skipped []Skipped
	// NotFound are the addresses that matched no account here.
	NotFound []string
	// People is each person of the archive with the roles and what the restore
	// does: "add", or the reason it does not. At most MaxPreviewPeople.
	People []MemberLine
}

// MaxPreviewPeople is how many people the preview names one by one.
const MaxPreviewPeople = 500

// MemberLine is one person of the preview.
type MemberLine struct {
	Email  string
	Roles  []string
	Action string
}

// MembersAccess is the product side of the members category.
type MembersAccess interface {
	// May says whether the person holds the rights to read the members of the
	// project (a backup) and to add members to it (a restore).
	May(ctx context.Context, project objectids.ProjectID, person objectids.UserID) (bool, error)
	// Read lists the members that a backup may carry: no reserved account and no
	// internal role.
	Read(ctx context.Context, project objectids.ProjectID) ([]MemberRecord, error)
	// Restore matches the members with the accounts of this installation and, when
	// write is true, adds the ones that may be added, in one transaction. With
	// write false it changes nothing and answers what write would do. A target
	// that is not valid yet (a new project) is matched without the role check.
	Restore(ctx context.Context, target objectids.ProjectID, person objectids.UserID, members []MemberRecord, write bool) (MembersOutcome, error)
}

// buildMembers reads the members for the archive.
func (s *Service) buildMembers(ctx context.Context, project objectids.ProjectID, person objectids.UserID) ([]byte, int, error) {
	if s.Members == nil {
		return nil, 0, ErrMembersNotAllowed
	}
	may, err := s.Members.May(ctx, project, person)
	if err != nil || !may {
		return nil, 0, ErrMembersNotAllowed
	}
	members, err := s.Members.Read(ctx, project)
	if err != nil {
		return nil, 0, errors.New("projectbackup: the members could not be read")
	}
	if len(members) > MaxMembers {
		return nil, 0, ErrLimits
	}
	sort.Slice(members, func(i, j int) bool { return members[i].User < members[j].User })
	data, err := json.Marshal(MembersFile{Members: members})
	if err != nil {
		return nil, 0, err
	}
	if len(data) > MaxMembersBytes {
		return nil, 0, ErrLimits
	}
	return data, len(members), nil
}

// readMembers reads members.json of an archive.
func readMembers(o *Opened) (MembersFile, error) {
	var file MembersFile
	if _, present := o.Manifest.Entry(MembersName); !present {
		return file, ErrUnreadable
	}
	reader, err := o.Reader.Open(MembersName)
	if err != nil {
		return file, err
	}
	defer func() { _ = reader.Close() }()
	if err := json.NewDecoder(reader).Decode(&file); err != nil {
		return MembersFile{}, ErrUnreadable
	}
	if len(file.Members) > MaxMembers {
		return MembersFile{}, ErrLimits
	}
	return file, nil
}

// planMembers says what a restore of the members would do, for the preview.
func (s *Service) planMembers(ctx context.Context, o *Opened, target objectids.ProjectID, person objectids.UserID) (MembersOutcome, error) {
	if s.Members == nil {
		return MembersOutcome{}, ErrMembersNotAllowed
	}
	file, err := readMembers(o)
	if err != nil {
		return MembersOutcome{}, err
	}
	return s.Members.Restore(ctx, target, person, file.Members, false)
}

// restoreMembers adds the members, after the definitions are written.
func (s *Service) restoreMembers(ctx context.Context, o *Opened, target objectids.ProjectID, person objectids.UserID) (MembersOutcome, error) {
	if s.Members == nil {
		return MembersOutcome{}, ErrMembersNotAllowed
	}
	may, err := s.Members.May(ctx, target, person)
	if err != nil || !may {
		return MembersOutcome{}, ErrMembersNotAllowed
	}
	file, err := readMembers(o)
	if err != nil {
		return MembersOutcome{}, err
	}
	return s.Members.Restore(ctx, target, person, file.Members, true)
}
