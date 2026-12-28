package workerdelegation

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The fixtures name an object by a small number; these helpers turn it into
// the GUID the object has, as a value (pid, aid, vid, tid) or as the quoted
// JSON text of a frozen input (pj, aj, vj, tj).

func pid(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }

func aid(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

// gid is the id of a delegation grant.
func gid(n uint64) objectids.ObjectID { return objectids.V4FromTestNumber[objectids.ObjectID](n) }

func vid(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

func tid(n uint64) objectids.ToolkitID { return objectids.ToolkitIDFromTestNumber(n) }

func pj(n uint64) string { return strconv.Quote(pid(n).String()) }

func aj(n uint64) string { return strconv.Quote(aid(n).String()) }

func vj(n uint64) string { return strconv.Quote(vid(n).String()) }

func tj(n uint64) string { return strconv.Quote(tid(n).String()) }
