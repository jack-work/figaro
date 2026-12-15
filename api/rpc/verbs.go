package rpc

import (
	"maps"
	"slices"
)

type Verb string

const (
	VerbRead   Verb = "read"
	VerbListen Verb = "listen"
	VerbSend   Verb = "send"
	VerbFork   Verb = "fork"
	VerbSet    Verb = "set"
	VerbCreate Verb = "create"
	VerbMint   Verb = "mint"
	VerbKill   Verb = "kill"
	VerbAdmin  Verb = "admin"
	VerbUse    Verb = "use"
	VerbJoin   Verb = "join"
	VerbDecide Verb = "decide"
	VerbAdopt  Verb = "adopt"
	VerbLease  Verb = "lease"
	VerbSay    Verb = "say"
	VerbDelete Verb = "delete"

	VerbCast    Verb = "cast"
	VerbSucceed Verb = "succeed"
	VerbList    Verb = "list"
)

func Verbs() []Verb {
	return []Verb{VerbRead, VerbListen, VerbSend, VerbFork, VerbSet, VerbCreate, VerbMint, VerbKill, VerbAdmin, VerbUse, VerbJoin, VerbDecide, VerbAdopt, VerbLease, VerbSay, VerbDelete, VerbCast, VerbSucceed, VerbList}
}

const VerbNone Verb = ""

var methodVerbs = map[string]Verb{
	MethodHello:           VerbNone,
	MethodEndpointPresent: VerbListen,

	MethodAriaFrame:      VerbListen,
	MethodTurnDone:       VerbListen,
	MethodFormDelta:      VerbListen,
	MethodFollow:         VerbListen,
	MethodUnfollow:       VerbListen,
	MethodAriaClosed:     VerbListen,
	MethodEndpointLapsed: VerbListen,

	MethodQua:         VerbSend,
	MethodInterrupt:   VerbSend,
	MethodQueueUpdate: VerbSend,
	MethodQueueDelete: VerbSend,

	MethodDecide: VerbDecide,

	MethodWorkerPages:   VerbLease,
	MethodWorkerLease:   VerbLease,
	MethodWorkerRelease: VerbLease,
	MethodWorkerDeliver: VerbLease,
	MethodWorkerSay:     VerbSay,

	MethodQueued:  VerbRead,
	MethodRead:    VerbRead,
	MethodContext: VerbRead,
	MethodForm:    VerbRead,
	MethodIR:      VerbRead,
	MethodLineage: VerbRead,
	MethodFormLog: VerbRead,
	MethodScopes:  VerbRead,
	MethodGrants:  VerbRead,
	MethodList:    VerbRead,
	MethodAttach:  VerbRead,
	MethodOutfits: VerbRead,

	MethodModelsWant:    VerbRead,
	MethodNodeResolve:   VerbRead,
	MethodTroupeMembers: VerbRead,
	MethodImportStatus:  VerbRead,
	MethodNodeLearn:     VerbRead,

	MethodSet:       VerbSet,
	MethodFormApply: VerbSet,
	MethodReroute:   VerbSet,
	MethodStudy:     VerbSet,
	MethodDrop:      VerbSet,
	MethodCast:      VerbSet,
	MethodPromote:   VerbSet,
	MethodDemote:    VerbSet,
	MethodSeat:      VerbSet,
	MethodPlace:     VerbSet,

	MethodParked: VerbRead,
	MethodAccept: VerbAdopt,
	MethodRefuse: VerbAdopt,

	MethodCreate:     VerbMint,
	MethodFormCreate: VerbCreate,
	MethodFormBind:   VerbCreate,
	MethodImport:     VerbCreate,

	MethodImportBegin:  VerbCreate,
	MethodImportChunk:  VerbCreate,
	MethodImportCommit: VerbCreate,
	MethodImportAbort:  VerbCreate,

	MethodFork:          VerbFork,
	MethodKill:          VerbKill,
	MethodReapedRestore: VerbSet,
	MethodGCPlan:        VerbKill,
	MethodGCApply:       VerbKill,
	MethodGCUndo:        VerbSet,
	MethodModelsPick:    VerbSet,
	MethodMove:          VerbKill,

	MethodNormalize:         VerbAdmin,
	MethodGC:                VerbAdmin,
	MethodModelsRefresh:     VerbAdmin,
	MethodBind:              VerbAdmin,
	MethodResolve:           VerbAdmin,
	MethodUnbind:            VerbAdmin,
	MethodHop:               VerbAdmin,
	MethodAngelusInfo:       VerbAdmin,
	MethodStatus:            VerbAdmin,
	MethodMemCollect:        VerbAdmin,
	MethodPprofArm:          VerbAdmin,
	MethodResidents:         VerbAdmin,
	MethodAdmission:         VerbAdmin,
	MethodQuarantineList:    VerbAdmin,
	MethodQuarantineRelease: VerbAdmin,
	MethodOutfitReload:      VerbAdmin,
	MethodConfigure:         VerbAdmin,
	MethodSaveBindings:      VerbAdmin,
	MethodHaltAndStop:       VerbAdmin,
	MethodProviderLedger:    VerbAdmin,
	MethodTroupeEntries:     VerbAdmin,
	MethodTroupeLeave:       VerbAdmin,

	MethodTroupePolicy:    VerbRead,
	MethodTroupePolicySet: VerbAdmin,

	MethodTroupeAPIKeyList:   VerbRead,
	MethodTroupeAPIKeyMint:   VerbAdmin,
	MethodTroupeAPIKeyRevoke: VerbAdmin,

	MethodTroupeSign:     VerbJoin,
	MethodTroupeIdentity: VerbJoin,
}

func GuardedMethods() []string {
	return slices.Sorted(maps.Keys(methodVerbs))
}

func VerbOf(method string) (Verb, bool) {
	v, ok := methodVerbs[method]
	return v, ok
}

var sufficientVerbs = map[string][]Verb{
	MethodAttach: {VerbSend},
	MethodDecide: {VerbSend},
}

func VerbsOf(method string) ([]Verb, bool) {
	v, ok := methodVerbs[method]
	if !ok {
		return nil, false
	}
	return append([]Verb{v}, sufficientVerbs[method]...), true
}
