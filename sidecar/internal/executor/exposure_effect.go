package executor

import (
	"context"
	"reflect"
)

type exposureProof struct {
	OID       uint32   `json:"oid"`
	Owner     uint32   `json:"owner_oid"`
	ACL       []string `json:"acl"`
	Public    []string `json:"public"`
	Inherited bool     `json:"default_acl"`
	RLS       bool     `json:"rls"`
}

func (t exposureTarget) proof() exposureProof {
	return exposureProof{OID: t.oid, Owner: t.ownerOID, ACL: t.acl, Public: t.publicPrivs,
		Inherited: t.inherited, RLS: t.rls}
}

func checkExposurePrior(state map[string]any, t exposureTarget) error {
	before, ok := state["exposure_prior"].(exposureProof)
	if ok && !reflect.DeepEqual(before, t.proof()) {
		return errTargetChanged
	}
	return nil
}

func exposureEffectTarget(ctx context.Context, q exposureQuerier, stmt exposureStmt) (
	effectTarget, error) {
	t, err := readExposureCatalog(ctx, q, stmt, false)
	if err != nil {
		return effectTarget{}, err
	}
	p := t.proof()
	return effectTarget{Kind: "exposure", Object: stmt.qualified(), Present: true,
		ObjectOID: t.oid, TableOID: t.oid, Exposure: &p}, nil
}
