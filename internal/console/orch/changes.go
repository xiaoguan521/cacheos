package orch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	agentv1 "github.com/xiaoguan521/cacheos/api/gen/agent/v1"
	"github.com/xiaoguan521/cacheos/internal/agent/instance"
	"github.com/xiaoguan521/cacheos/internal/console/store"
	"github.com/xiaoguan521/cacheos/internal/console/store/query"
	"github.com/xiaoguan521/cacheos/internal/paramcat"
)

// ParamChange 是一次参数变更请求。
type ParamChange struct {
	Set     map[string]string `json:"set"`     // 新值
	Reset   []string          `json:"reset"`   // 恢复默认值
	Note    string            `json:"note"`    // 变更说明（必填）
	Restart bool              `json:"restart"` // 有需重启参数时是否立即滚动重启；否则实例停在 pending_restart
	// Switchover 滚动重启到主节点时先做协调切换（从节点追平后互换角色），避免主节点重启期间不可写
	Switchover bool `json:"switchover"`
	// ParentRevisionID 乐观锁：非空时部署单元当前参数版本必须等于它，否则返回 ErrRevisionConflict
	ParentRevisionID string `json:"parent_revision_id,omitempty"`
}

// 参数版本相关错误（API 层映射为 409）。
var (
	ErrRevisionConflict = errors.New("parameter revision changed, refresh and retry")
	ErrSameRevision     = errors.New("target revision is the current revision")
)

// Preview 是变更预检结果（规格书 6.3 第 2 步：diff、可热改 / 需重启分组）。
type Preview struct {
	Revision string            `json:"base_revision"`
	Changed  map[string]string `json:"changed"`
	Old      map[string]string `json:"old"`
	Hot      []string          `json:"hot"`
	Restart  []string          `json:"restart"`
}

func (s *Service) revParams(id string) (map[string]string, error) {
	rq := s.q().ParamRevision
	rev, err := rq.WithContext(context.Background()).Where(rq.ID.Eq(id)).First()
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	return m, json.Unmarshal([]byte(rev.Params), &m)
}

// PreviewParams 计算变更后的参数与差异，不做任何改动。
func (s *Service) PreviewParams(unitID uint, ch ParamChange) (*Preview, map[string]string, error) {
	u, err := store.First[store.Unit](s.Store, unitID)
	if err != nil {
		return nil, nil, err
	}
	old, err := s.revParams(u.RevisionID)
	if err != nil {
		return nil, nil, err
	}
	next := map[string]string{}
	for k, v := range old {
		next[k] = v
	}
	set, err := paramcat.NormalizeAll(ch.Set)
	if err != nil {
		return nil, nil, invalid("%v", err)
	}
	for k, v := range set {
		next[k] = v
	}
	for _, k := range ch.Reset {
		p, ok := paramcat.Lookup(k)
		if !ok {
			return nil, nil, invalid("%s: %v", k, paramcat.ErrUnknown)
		}
		if p.Name == "maxmemory" {
			return nil, nil, invalid("maxmemory cannot be reset")
		}
		delete(next, p.Name)
	}
	changed, hot, restart := paramcat.Diff(old, next)
	pv := &Preview{Revision: u.RevisionID, Changed: changed, Old: map[string]string{}, Hot: hot, Restart: restart}
	for k := range changed {
		if v, ok := old[k]; ok {
			pv.Old[k] = v
		} else if p, ok := paramcat.Lookup(k); ok {
			pv.Old[k] = p.Default
		}
	}
	if len(changed) > 0 {
		if _, err := s.preflightParamChange(u, next); err != nil {
			return nil, nil, err
		}
	}
	return pv, next, nil
}

// targetMemoryMB converts the managed maxmemory value back to the unit's
// integer memory size. Unit memory and maxmemory must not drift apart.
func targetMemoryMB(raw string, fallback uint32) (uint32, uint64, error) {
	if strings.TrimSpace(raw) == "" {
		if fallback == 0 {
			return 0, 0, invalid("maxmemory is required for a managed unit")
		}
		return fallback, uint64(fallback) << 20, nil
	}
	b, err := paramcat.ParseMemory(raw)
	if err != nil || b <= 0 {
		if err == nil {
			err = errors.New("maxmemory must be greater than zero")
		}
		return 0, 0, invalid("%v", err)
	}
	const megabyte = int64(1 << 20)
	if b%megabyte != 0 || b/megabyte < 64 || b/megabyte > 1<<20 {
		return 0, 0, invalid("maxmemory must be a whole value between 64 and 1048576 MB")
	}
	return uint32(b / megabyte), uint64(b), nil
}

// preflightParamChange checks the two data-safety gates before an operation is
// recorded: a new maxmemory must leave 10% above used_memory, and persistence
// must have enough free space for a rewrite copy.
func (s *Service) preflightParamChange(u *store.Unit, next map[string]string) (uint32, error) {
	mb, maxMemory, err := targetMemoryMB(next["maxmemory"], u.MemoryMB)
	if err != nil {
		return 0, err
	}
	insts, err := s.unitInstances(u.ID)
	if err != nil {
		return 0, err
	}
	for _, in := range insts {
		if in.Kind != "server" {
			continue
		}
		if err := instance.ValidateMaxMemory(maxMemory, in.UsedMemory); err != nil {
			return 0, invalid("%s: %v", s.instName(in), err)
		}
		if instance.ParamsNeedPersistence(next) {
			h, err := s.host(in.HostID)
			if err != nil {
				return 0, err
			}
			if err := instance.ValidatePersistenceDisk(h.DiskFreeBytes, maxMemory, in.UsedMemory); err != nil {
				return 0, invalid("%s: %v", s.instName(in), err)
			}
		}
	}
	return mb, nil
}

func (s *Service) unitInstances(unitID uint) ([]*store.Instance, error) {
	iq := s.q().Instance
	return iq.WithContext(context.Background()).Where(iq.UnitID.Eq(unitID)).Order(iq.ID).Find()
}

// rollingOrder：从节点在前、主节点最后（滚动变更时始终保留可写的主节点直到最后一步）。
func rollingOrder(insts []*store.Instance) []*store.Instance {
	out := append([]*store.Instance(nil), insts...)
	sort.SliceStable(out, func(i, j int) bool { return isMaster(out[j]) && !isMaster(out[i]) })
	return out
}

func isMaster(in *store.Instance) bool {
	if in.Role != "" {
		return in.Role == "master"
	}
	return in.Desired == "master"
}

// ApplyParams 生成新参数版本并逐实例下发（从节点在前）。任一实例失败：已改的实例回滚到原版本，变更记为 ROLLED_BACK。
func (s *Service) ApplyParams(unitID uint, ch ParamChange, by string) (*store.Operation, error) {
	if strings.TrimSpace(ch.Note) == "" {
		return nil, invalid("note is required")
	}
	pv, next, err := s.PreviewParams(unitID, ch)
	if err != nil {
		return nil, err
	}
	if ch.ParentRevisionID != "" && pv.Revision != ch.ParentRevisionID {
		return nil, ErrRevisionConflict
	}
	if len(pv.Changed) == 0 {
		return nil, ErrNoChanges
	}
	u, err := store.First[store.Unit](s.Store, unitID)
	if err != nil {
		return nil, err
	}
	targetMB, _, err := targetMemoryMB(next["maxmemory"], u.MemoryMB)
	if err != nil {
		return nil, err
	}
	var addMemoryMB uint64
	if targetMB > u.MemoryMB {
		addMemoryMB = uint64(targetMB-u.MemoryMB) * uint64(u.Shards*(1+u.Replicas))
	}
	if err := s.licenseCheck(0, addMemoryMB); err != nil {
		return nil, err
	}
	var run *opRun
	var rev *store.ParamRevision
	err = s.q().Transaction(func(tx *query.Query) error {
		var e error
		if run, e = s.start(tx, unitID, "params", ch, by); e != nil {
			return e
		}
		// 单元锁已由 start 获取：此处重读当前版本，确认乐观锁仍成立（与预检之间不能被其他变更抢先）
		if ch.ParentRevisionID != "" {
			uq := tx.Unit
			cur, e := uq.WithContext(context.Background()).Where(uq.ID.Eq(unitID)).First()
			if e != nil {
				return e
			}
			if cur.RevisionID != ch.ParentRevisionID {
				return ErrRevisionConflict
			}
		}
		rev, e = s.newRevision(tx, unitID, pv.Revision, next, ch.Note, by)
		return e
	})
	if err != nil {
		return nil, err
	}
	s.background(run, func(ctx context.Context, r *opRun) error { return s.runParams(ctx, r, unitID, pv, rev, ch, targetMB) })
	return run.op, nil
}

// RollbackParams 把部署单元参数回滚到历史版本 target。做法是把目标版本的全量参数作为一次新的参数变更
// 交给 ApplyParams：生成新版本（不改写历史），并走同一套操作记录、单元锁与审批流程。
func (s *Service) RollbackParams(unitID uint, target string, ch ParamChange, by string) (*store.Operation, error) {
	if strings.TrimSpace(ch.ParentRevisionID) == "" {
		return nil, invalid("parent_revision_id is required")
	}
	if strings.TrimSpace(ch.Note) == "" {
		return nil, invalid("note is required")
	}
	u, err := store.First[store.Unit](s.Store, unitID)
	if err != nil {
		return nil, err
	}
	if target == u.RevisionID {
		return nil, ErrSameRevision
	}
	if ch.ParentRevisionID != u.RevisionID {
		return nil, ErrRevisionConflict
	}
	rq := s.q().ParamRevision
	rev, err := rq.WithContext(context.Background()).Where(rq.ID.Eq(target), rq.UnitID.Eq(unitID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	want := map[string]string{}
	if err := json.Unmarshal([]byte(rev.Params), &want); err != nil {
		return nil, err
	}
	// 历史版本中若含当前参数目录之外的参数，明确拒绝，不静默丢弃
	if _, err := paramcat.NormalizeAll(want); err != nil {
		return nil, fmt.Errorf("%w: 历史版本 %s 含有当前参数目录之外的参数（%v），无法回滚", ErrInvalid, target, err)
	}
	cur, err := s.revParams(u.RevisionID)
	if err != nil {
		return nil, err
	}
	var reset []string
	for k := range cur {
		if _, ok := want[k]; !ok {
			reset = append(reset, k)
		}
	}
	sort.Strings(reset)
	ch.Set = want
	ch.Reset = reset
	return s.ApplyParams(unitID, ch, by)
}

func (s *Service) runParams(ctx context.Context, r *opRun, unitID uint, pv *Preview, rev *store.ParamRevision, ch ParamChange, targetMemoryMB uint32) error {
	insts, err := s.unitInstances(unitID)
	if err != nil {
		r.finish(store.OpFailed, err.Error())
		return err
	}
	var done []*store.Instance
	pending := false
	for _, in := range rollingOrder(insts) {
		if in.Kind != "server" {
			continue
		}
		name := s.instName(in)
		res, err := s.send(ctx, in.HostID, &agentv1.ApplyParams{Port: in.Port, RevisionId: rev.ID, ParentRevisionId: in.AppliedRev, Params: pv.Changed, RestartRequired: pv.Restart})
		if err != nil {
			r.step("参数下发 "+name, in.ID, "failed", err.Error())
			s.rollbackParams(ctx, r, done, pv, rev)
			r.finish(store.OpRolledBack, err.Error())
			return err
		}
		st := "ok"
		if res.Status == agentv1.CommandResult_PENDING_RESTART {
			st, pending = "pending_restart", true
		}
		r.step("参数下发 "+name, in.ID, st, res.Details["pending"])
		iq := s.q().Instance
		_, _ = iq.WithContext(ctx).Where(iq.ID.Eq(in.ID)).Update(iq.AppliedRev, rev.ID)
		in.AppliedRev = rev.ID
		s.saveStatus(in, res.GetInstance())
		done = append(done, in)
	}
	uq := s.q().Unit
	_, _ = uq.WithContext(ctx).Where(uq.ID.Eq(unitID)).UpdateSimple(uq.RevisionID.Value(rev.ID), uq.MemoryMB.Value(targetMemoryMB))
	if pending && ch.Restart {
		if err := s.rollingRestart(ctx, r, unitID, ch.Switchover); err != nil {
			// A rolling restart timeout is deliberately resumable by an operator,
			// but never auto-continued.  The parameter writes remain applied and
			// the operation records the exact stopping point in its steps.
			r.finish(store.OpPaused, "parameters applied, rolling restart paused: "+err.Error())
			return err
		}
	}
	r.finish(store.OpApplied, "")
	return nil
}

// rollbackParams 把已经应用新版本的实例改回旧值（新版本 → 旧版本号，parent 为新版本）。
func (s *Service) rollbackParams(ctx context.Context, r *opRun, done []*store.Instance, pv *Preview, rev *store.ParamRevision) {
	for i := len(done) - 1; i >= 0; i-- {
		in := done[i]
		_, err := s.send(ctx, in.HostID, &agentv1.ApplyParams{Port: in.Port, RevisionId: pv.Revision, ParentRevisionId: rev.ID, Params: pv.Old, RestartRequired: pv.Restart})
		if err != nil {
			r.step("回滚 "+s.instName(in), in.ID, "failed", err.Error())
			continue
		}
		iq := s.q().Instance
		_, _ = iq.WithContext(ctx).Where(iq.ID.Eq(in.ID)).Update(iq.AppliedRev, pv.Revision)
		r.step("回滚 "+s.instName(in), in.ID, "rolled_back", "")
	}
}

func (s *Service) instName(in *store.Instance) string {
	h, err := s.host(in.HostID)
	if err != nil {
		return fmt.Sprintf("#%d:%d", in.HostID, in.Port)
	}
	return fmt.Sprintf("%s:%d", h.Name, in.Port)
}

// rollingRestart 逐个重启：从节点在前，每个重启后等复制链路恢复；主节点可先协调切换再重启。
func (s *Service) rollingRestart(ctx context.Context, r *opRun, unitID uint, switchover bool) error {
	return s.rollingRestartNamed(ctx, r, unitID, switchover, "重启 ", "等待复制恢复 ")
}

// rollingRestartNamed is also used by an engine-upgrade rollback. Distinct
// durable step names are required so rollback can restart instances that were
// already successfully restarted during the failed forward rollout.
func (s *Service) rollingRestartNamed(ctx context.Context, r *opRun, unitID uint, switchover bool, restartPrefix, linkPrefix string) error {
	insts, err := s.unitInstances(unitID)
	if err != nil {
		return err
	}
	order := rollingOrder(insts)
	for _, in := range order {
		if isMaster(in) && switchover && len(order) > 1 && !r.hasSuccessfulStepPrefix("协调切换") && !r.hasSuccessfulStepPrefix("集群故障切换") && !r.hasSuccessfulStepPrefix("哨兵故障切换") {
			if err := s.failover(ctx, r, unitID); err != nil {
				return err
			}
			// 切换后旧主节点已是从节点，最后重启它
		}
		restartName := restartPrefix + s.instName(in)
		if !r.hasSuccessfulStep(restartName, in.ID) {
			res, err := s.send(ctx, in.HostID, &agentv1.InstanceAction{Port: in.Port, Action: agentv1.InstanceAction_RESTART})
			if err != nil {
				r.step(restartName, in.ID, "failed", err.Error())
				return err
			}
			s.saveStatus(in, res.GetInstance())
			r.step(restartName, in.ID, "ok", "")
		}
		linkName := linkPrefix + s.instName(in)
		if !r.hasSuccessfulStep(linkName, in.ID) {
			if err := s.waitLink(ctx, unitID, in); err != nil {
				r.step(linkName, in.ID, "failed", err.Error())
				return err
			}
			r.step(linkName, in.ID, "ok", "")
		}
	}
	return nil
}

// waitLink 等待刚重启的从节点复制链路为 up，且它已处理的偏移不低于主节点的偏移快照（规格书 6.4 第 1 步）。
//
// 两个偏移必须分别从两端读取：从节点自己 INFO 里的 master_repl_offset 与它已处理的偏移本来就相等，
// 拿它们比较永远「已追平」。快照在链路恢复后只取一次，之后主节点的新写入不计入，避免写入压力下永远追不上。
// 主节点（含没有从节点的单实例单元）直接通过。超时返回错误，由调用方暂停整个编排，不自动继续。
func (s *Service) waitLink(ctx context.Context, unitID uint, in *store.Instance) error {
	deadline := time.Now().Add(linkWait)
	target := int64(-1)
	for time.Now().Before(deadline) {
		res, err := s.send(ctx, in.HostID, &agentv1.Probe{Port: in.Port})
		if err == nil {
			st := res.GetInstance()
			s.saveStatus(in, st)
			if st.GetRole() == "master" {
				return nil
			}
			if st.GetMasterLinkStatus() == "up" {
				if target < 0 {
					if off, ok := s.masterOffset(ctx, unitID, in, st); ok {
						target = off
					}
				}
				if target >= 0 && replicaCaughtUp(res.GetDetails(), target) {
					return nil
				}
			}
		}
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	if target < 0 {
		return fmt.Errorf("replication link did not come up, or the master's offset could not be read, within %s", linkWait)
	}
	return fmt.Errorf("replica did not reach the master's replication offset %d within %s", target, linkWait)
}

// linkWait 是滚动重启中每一步的等待上限（规格书 6.4：默认 120 秒）。
const linkWait = 2 * time.Minute

// masterOffset 读取从节点 replica 当前所跟随主节点的复制流偏移（主节点探测结果中的 repl_offset）。
// 单元内只有一个主节点时直接取它；有多个（切换过程中短暂出现）时按从节点上报的 master_host:master_port 匹配。
func (s *Service) masterOffset(ctx context.Context, unitID uint, replica *store.Instance, st *agentv1.InstanceStatus) (int64, bool) {
	insts, err := s.unitInstances(unitID)
	if err != nil {
		return 0, false
	}
	type cand struct {
		in     *store.Instance
		offset int64
	}
	var masters []cand
	for _, m := range insts {
		if m.ID == replica.ID {
			continue
		}
		res, err := s.send(ctx, m.HostID, &agentv1.Probe{Port: m.Port})
		if err != nil || res.GetInstance().GetRole() != "master" {
			continue
		}
		off, ok := parseOffset(res.GetDetails(), "repl_offset")
		if !ok {
			continue
		}
		masters = append(masters, cand{m, off})
	}
	if len(masters) == 1 {
		return masters[0].offset, true
	}
	for _, c := range masters {
		h, err := s.host(c.in.HostID)
		if err == nil && h.Address == st.GetMasterHost() && c.in.Port == st.GetMasterPort() {
			return c.offset, true
		}
	}
	return 0, false
}

// replicaCaughtUp 判断从节点探测结果中的已处理偏移 replica_offset 是否已达到主节点偏移快照 target。
func replicaCaughtUp(details map[string]string, target int64) bool {
	off, ok := parseOffset(details, "replica_offset")
	return ok && off >= target
}

func parseOffset(details map[string]string, key string) (int64, bool) {
	v, ok := details[key]
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	return n, err == nil && n >= 0
}

// Action 对整个部署单元执行启动 / 停止 / 滚动重启。停止时主节点最后停、启动时主节点先启。
func (s *Service) Action(unitID uint, action string, switchover bool, by string) (*store.Operation, error) {
	var a agentv1.InstanceAction_Action
	switch action {
	case "start":
		a = agentv1.InstanceAction_START
	case "stop":
		a = agentv1.InstanceAction_STOP
	case "restart":
		a = agentv1.InstanceAction_RESTART
	default:
		return nil, invalid("unknown action %q", action)
	}
	var run *opRun
	err := s.q().Transaction(func(tx *query.Query) error {
		var e error
		run, e = s.start(tx, unitID, action, map[string]any{"action": action, "switchover": switchover}, by)
		return e
	})
	if err != nil {
		return nil, err
	}
	s.background(run, func(ctx context.Context, r *opRun) error {
		return s.runAction(ctx, r, unitID, a, switchover)
	})
	return run.op, nil
}

func (s *Service) runAction(ctx context.Context, r *opRun, unitID uint, a agentv1.InstanceAction_Action, switchover bool) error {
	var err error
	if a == agentv1.InstanceAction_RESTART {
		err = s.rollingRestart(ctx, r, unitID, switchover)
	} else {
		err = s.simpleAction(ctx, r, unitID, a)
	}
	status := "running"
	if a == agentv1.InstanceAction_STOP {
		status = "stopped"
	}
	if err != nil {
		uq := s.q().Unit
		_, _ = uq.WithContext(ctx).Where(uq.ID.Eq(unitID)).Update(uq.Status, "degraded")
		if a == agentv1.InstanceAction_RESTART {
			r.finish(store.OpPaused, "rolling restart paused: "+err.Error())
		} else {
			r.finish(store.OpFailed, err.Error())
		}
		return err
	}
	uq := s.q().Unit
	_, _ = uq.WithContext(ctx).Where(uq.ID.Eq(unitID)).Update(uq.Status, status)
	r.finish(store.OpApplied, "")
	return nil
}

func (s *Service) simpleAction(ctx context.Context, r *opRun, unitID uint, a agentv1.InstanceAction_Action) error {
	insts, err := s.unitInstances(unitID)
	if err != nil {
		return err
	}
	order := rollingOrder(insts)
	if a == agentv1.InstanceAction_START { // 主节点先启动，从节点随后接上
		for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
			order[i], order[j] = order[j], order[i]
		}
	}
	verb := map[agentv1.InstanceAction_Action]string{agentv1.InstanceAction_START: "启动", agentv1.InstanceAction_STOP: "停止"}[a]
	for _, in := range order {
		res, err := s.send(ctx, in.HostID, &agentv1.InstanceAction{Port: in.Port, Action: a})
		if err != nil {
			r.step(verb+" "+s.instName(in), in.ID, "failed", err.Error())
			return err
		}
		s.saveStatus(in, res.GetInstance())
		r.step(verb+" "+s.instName(in), in.ID, "ok", "")
	}
	return nil
}

// Failover 主从切换（协调切换：从节点追平后互换角色，不丢数据）。
func (s *Service) Failover(unitID uint, by string) (*store.Operation, error) {
	u, err := store.First[store.Unit](s.Store, unitID)
	if err != nil {
		return nil, err
	}
	if u.Mode != store.ModeReplication && u.Mode != store.ModeSentinel && u.Mode != store.ModeCluster {
		return nil, invalid("switchover is only available for replication, sentinel or cluster units")
	}
	var run *opRun
	err = s.q().Transaction(func(tx *query.Query) error {
		var e error
		run, e = s.start(tx, unitID, "failover", map[string]any{}, by)
		return e
	})
	if err != nil {
		return nil, err
	}
	s.background(run, func(ctx context.Context, r *opRun) error {
		if err := s.failover(ctx, r, unitID); err != nil {
			r.finish(store.OpFailed, err.Error())
			return err
		}
		r.finish(store.OpApplied, "")
		return nil
	})
	return run.op, nil
}

func (s *Service) failover(ctx context.Context, r *opRun, unitID uint) error {
	u, err := store.First[store.Unit](s.Store, unitID)
	if err != nil {
		return err
	}
	insts, err := s.unitInstances(unitID)
	if err != nil {
		return err
	}
	if u.Mode == store.ModeCluster {
		for _, in := range insts {
			if in.Kind == "server" && in.Desired == "replica" {
				if _, err := s.send(ctx, in.HostID, &agentv1.Failover{Port: in.Port, Mode: agentv1.Failover_CLUSTER, TimeoutMs: 10000}); err != nil {
					return err
				}
				r.step("集群故障切换 "+s.instName(in), in.ID, "ok", "")
				return nil
			}
		}
		return errors.New("cluster has no replica to fail over")
	}
	if u.Mode == store.ModeSentinel {
		for _, in := range insts {
			if in.Kind == "sentinel" {
				if _, err := s.send(ctx, in.HostID, &agentv1.Failover{Port: in.Port, Mode: agentv1.Failover_SENTINEL, SentinelMasterName: u.SentinelName, TimeoutMs: 10000}); err != nil {
					return err
				}
				r.step("哨兵故障切换 "+s.instName(in), in.ID, "ok", "")
				return nil
			}
		}
		return errors.New("sentinel unit has no sentinel instance")
	}
	var master *store.Instance
	for _, in := range insts {
		if isMaster(in) {
			master = in
		}
	}
	if master == nil || len(insts) < 2 {
		return errors.New("unit has no master with replicas")
	}
	if _, err := s.send(ctx, master.HostID, &agentv1.Failover{Port: master.Port, Mode: agentv1.Failover_COORDINATED, TimeoutMs: 10000}); err != nil {
		r.step("协调切换 "+s.instName(master), master.ID, "failed", err.Error())
		return err
	}
	// 重新探测全部实例，按实际角色更新期望角色
	newMaster := ""
	var promoted *store.Instance
	upstream := map[uint]*agentv1.InstanceStatus{} // 实例 ID → 切换后探测到的状态
	for _, in := range insts {
		res, err := s.send(ctx, in.HostID, &agentv1.Probe{Port: in.Port})
		if err != nil {
			continue
		}
		st := res.GetInstance()
		upstream[in.ID] = st
		s.saveStatus(in, st)
		in.Role = st.GetRole()
		desired := "replica"
		if st.GetRole() == "master" {
			desired, newMaster, promoted = "master", s.instName(in), in
		}
		iq := s.q().Instance
		_, _ = iq.WithContext(ctx).Where(iq.ID.Eq(in.ID)).Update(iq.Desired, desired)
		in.Desired = desired
	}
	r.step("协调切换 "+s.instName(master), master.ID, "ok", "新主节点 "+newMaster)
	// FAILOVER 只让旧主节点改写配置（agent 在它身上执行 CONFIG REWRITE）。新主节点磁盘上的配置仍写着
	// replicaof 旧主：它一重启就变回旧主的从节点，而旧主的配置已指向新主，两边互为从节点，整组没有可写主。
	// 所以切换成功后，让新主节点把"我是主节点"写进配置。写不成要让操作人看到，不能吞掉。
	if promoted != nil && promoted.Kind == "server" {
		name := "持久化新主节点角色 " + s.instName(promoted)
		if _, err := s.send(ctx, promoted.HostID, &agentv1.SetReplication{Port: promoted.Port}); err != nil {
			r.step(name, promoted.ID, "failed", err.Error())
			return fmt.Errorf("switchover done, but the new master's role could not be written to its config (it would come back as a replica after a restart): %w", err)
		}
		r.step(name, promoted.ID, "ok", "")
		return s.repointReplicas(ctx, r, insts, promoted, upstream)
	}
	return nil
}

// repointReplicas 把仍然挂在旧上游下的从节点重新指向新主节点（REPLICAOF + CONFIG REWRITE）。
// 引擎的 FAILOVER 只让旧主节点改成新主节点的从节点；一主多从时，没被提升的从节点仍从旧主节点复制，
// 形成 新主 → 旧主 → 该节点 的链：复制延迟叠加，旧主节点一停它就失去上游，重启后配置里也还是旧上游。
// 已经指向新主节点的实例（旧主节点就是）不重复下发。失败要让操作人看到，不能吞掉。
func (s *Service) repointReplicas(ctx context.Context, r *opRun, insts []*store.Instance, promoted *store.Instance, probed map[uint]*agentv1.InstanceStatus) error {
	ph, err := store.First[store.Host](s.Store, promoted.HostID)
	if err != nil {
		return err
	}
	host := hostAddress(ph)
	for _, in := range insts {
		st := probed[in.ID]
		if in.ID == promoted.ID || in.Kind != "server" || st == nil {
			continue
		}
		if st.GetMasterHost() == host && st.GetMasterPort() == promoted.Port {
			continue
		}
		name := "把 " + s.instName(in) + " 重新指向新主节点 " + s.instName(promoted)
		req := &agentv1.SetReplication{Port: in.Port, ReplicaOf: &agentv1.ReplicaOf{Host: host, Port: promoted.Port}}
		if _, err := s.send(ctx, in.HostID, req); err != nil {
			r.step(name, in.ID, "failed", err.Error())
			return fmt.Errorf("switchover done, but %s could not be re-pointed to the new master (it still follows the old master): %w", s.instName(in), err)
		}
		r.step(name, in.ID, "ok", "")
	}
	return nil
}

// DeleteUnit 停止并删除部署单元的全部实例（数据目录在主机上移入回收区保留）。
func (s *Service) DeleteUnit(unitID uint, by string) (*store.Operation, error) {
	var run *opRun
	err := s.q().Transaction(func(tx *query.Query) error {
		var e error
		run, e = s.start(tx, unitID, "delete", map[string]any{}, by)
		return e
	})
	if err != nil {
		return nil, err
	}
	uq := s.q().Unit
	_, _ = uq.WithContext(context.Background()).Where(uq.ID.Eq(unitID)).Update(uq.Status, "deleting")
	s.background(run, func(ctx context.Context, r *opRun) error { return s.runDelete(ctx, r, unitID) })
	return run.op, nil
}

func (s *Service) runDelete(ctx context.Context, r *opRun, unitID uint) error {
	insts, _ := s.unitInstances(unitID)
	for _, in := range insts {
		for _, a := range []agentv1.InstanceAction_Action{agentv1.InstanceAction_STOP, agentv1.InstanceAction_DELETE} {
			if _, err := s.send(ctx, in.HostID, &agentv1.InstanceAction{Port: in.Port, Action: a}); err != nil && !strings.Contains(err.Error(), "NOT_FOUND") {
				r.step("删除 "+s.instName(in), in.ID, "failed", err.Error())
				uq := s.q().Unit
				_, _ = uq.WithContext(ctx).Where(uq.ID.Eq(unitID)).Update(uq.Status, "failed")
				r.finish(store.OpFailed, err.Error())
				return err
			}
		}
		iq := s.q().Instance
		_, _ = iq.WithContext(ctx).Where(iq.ID.Eq(in.ID)).Delete(in)
		r.step("删除 "+s.instName(in), in.ID, "ok", "")
	}
	aq := s.q().AclAccount
	_, _ = aq.WithContext(ctx).Where(aq.UnitID.Eq(unitID)).Delete()
	r.finish(store.OpApplied, "")
	uq := s.q().Unit
	_, _ = uq.WithContext(ctx).Where(uq.ID.Eq(unitID)).Delete(&store.Unit{ID: unitID})
	return nil
}

// AccountSpec 是业务账号请求。口令只在请求中出现一次，库中只存 sha256。
type AccountSpec struct {
	Name        string   `json:"name"`
	Password    string   `json:"password,omitempty"` // 为空且是新账号时自动生成
	KeyPatterns []string `json:"key_patterns"`
	Categories  []string `json:"categories"`
	Enabled     bool     `json:"enabled"`
	KeepOld     bool     `json:"keep_old_password"` // 轮换：新旧口令同时有效，直到下次修改
}

func safeAccountCategories(categories []string) []string {
	out := append([]string(nil), categories...)
	return append(out, "-@dangerous", "-flushall", "-flushdb", "-keys", "-debug", "-config")
}

// SaveAccount 新建或修改业务账号并同步到单元的全部实例；返回自动生成的口令（只此一次）。
func (s *Service) SaveAccount(ctx context.Context, unitID uint, spec AccountSpec, by string) (string, error) {
	aq := s.q().AclAccount
	a, err := aq.WithContext(ctx).Where(aq.UnitID.Eq(unitID), aq.Name.Eq(spec.Name)).First()
	if err != nil {
		a = &store.AclAccount{}
	}
	isNew := errors.Is(err, gorm.ErrRecordNotFound)
	if err != nil && !isNew {
		return "", err
	}
	generated := ""
	if spec.Password == "" && isNew {
		spec.Password = secret()[:24]
		generated = spec.Password
	}
	hashes := splitCSV(a.PassHashes)
	if spec.Password != "" {
		if len(spec.Password) < 12 {
			return "", invalid("password must be at least 12 characters")
		}
		h := sha256.Sum256([]byte(spec.Password))
		nh := hex.EncodeToString(h[:])
		if spec.KeepOld && len(hashes) > 0 {
			hashes = []string{nh, hashes[0]}
		} else {
			hashes = []string{nh}
		}
	}
	if len(spec.Categories) == 0 {
		spec.Categories = []string{"+@read", "+@write"}
	}
	// Dangerous commands are always denied last.  A caller may submit +@all
	// (or put -@dangerous before it); appending the explicit deny list here
	// keeps CONFIG/DEBUG/FLUSHALL/FLUSHDB/KEYS unavailable by construction.
	spec.Categories = safeAccountCategories(spec.Categories)
	a.UnitID, a.Name, a.Enabled, a.UpdatedBy, a.UpdatedAt = unitID, spec.Name, spec.Enabled, by, time.Now()
	a.PassHashes = strings.Join(hashes, ",")
	a.KeyPatterns = strings.Join(spec.KeyPatterns, ",")
	a.Categories = strings.Join(spec.Categories, ",")
	if err := instance.ValidateUser(AclUser(*a)); err != nil {
		return "", invalid("%v", err)
	}
	if err := aq.WithContext(ctx).Save(a); err != nil {
		return "", err
	}
	return generated, s.SyncAccounts(ctx, unitID)
}

// DeleteAccount 删除业务账号并同步。
func (s *Service) DeleteAccount(ctx context.Context, unitID uint, name string) error {
	aq := s.q().AclAccount
	if _, err := aq.WithContext(ctx).Where(aq.UnitID.Eq(unitID), aq.Name.Eq(name)).Delete(); err != nil {
		return err
	}
	return s.SyncAccounts(ctx, unitID)
}

// SyncAccounts 把库中的业务账号全量同步到单元的全部数据实例。
func (s *Service) SyncAccounts(ctx context.Context, unitID uint) error {
	users, err := s.aclUsers(unitID)
	if err != nil {
		return err
	}
	insts, err := s.unitInstances(unitID)
	if err != nil {
		return err
	}
	var errs []string
	for _, in := range insts {
		if in.Kind != "server" {
			continue
		}
		if _, err := s.send(ctx, in.HostID, &agentv1.SyncAcl{Port: in.Port, Users: users}); err != nil {
			errs = append(errs, s.instName(in)+": "+err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}
