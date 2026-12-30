package timeaccess

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// TableCheck summarizes existence and permission verification for one TimeAccess table.
type TableCheck struct {
	Table    string   `json:"table"`
	Required []string `json:"required"`
	Exists   bool     `json:"exists"`
	OK       bool     `json:"ok"`
	Missing  []string `json:"missing,omitempty"`
	Error    string   `json:"error,omitempty"`
}

const (
	sqlPermSelect = "SELECT"
	sqlPermInsert = "INSERT"
	sqlPermUpdate = "UPDATE"
	sqlPermDelete = "DELETE"
)

type timeaccessTableSpec struct {
	table string
	perms []string
}

func requiredTimeAccessTableSpecs() []timeaccessTableSpec {
	return []timeaccessTableSpec{
		{"dbo.TERMINALS", []string{sqlPermSelect}},
		{"dbo.PERSONAL", []string{sqlPermSelect}},
		{"dbo.ZUTRITT", []string{sqlPermSelect}},
		{"dbo.ZUTRITTSGRUPPEN", []string{sqlPermSelect}},
		{"dbo.BUCHUNGSDATEI", []string{sqlPermInsert}},
		{"dbo.BUZEITEN", []string{sqlPermSelect, sqlPermInsert, sqlPermUpdate}},
		{"dbo.TARIFBEARBEITUNGEN", []string{sqlPermSelect, sqlPermInsert, sqlPermUpdate}},
		{"dbo.ZUTRITTSDATEN", []string{sqlPermInsert}},
		{"dbo.FLAGS", []string{sqlPermSelect, sqlPermUpdate}},
		{"dbo.AUSWEISWARTESCHLANGE", []string{sqlPermSelect, sqlPermDelete}},
		{"dbo.EREIGNIS", []string{sqlPermInsert}},
	}
}

// VerifySchema performs a single read-only SQL round-trip verifying that every
// TimeAccess table required by seki exists and that the SQL login holds
// the required privileges.
func (s *MSSQLStore) VerifySchema(ctx context.Context) ([]TableCheck, error) {
	checkCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	const q = `
SELECT
	v.tbl,
	v.perm,
	CASE WHEN OBJECT_ID(v.tbl, 'U') IS NOT NULL THEN 1 ELSE 0 END AS tbl_exists,
	COALESCE(HAS_PERMS_BY_NAME(v.tbl, 'OBJECT', v.perm), 0) AS has_perm
FROM (VALUES
	('dbo.TERMINALS',            'SELECT'),
	('dbo.PERSONAL',             'SELECT'),
	('dbo.ZUTRITT',              'SELECT'),
	('dbo.ZUTRITTSGRUPPEN',      'SELECT'),
	('dbo.BUCHUNGSDATEI',        'INSERT'),
	('dbo.BUZEITEN',             'SELECT'),
	('dbo.BUZEITEN',             'INSERT'),
	('dbo.BUZEITEN',             'UPDATE'),
	('dbo.TARIFBEARBEITUNGEN',   'SELECT'),
	('dbo.TARIFBEARBEITUNGEN',   'INSERT'),
	('dbo.TARIFBEARBEITUNGEN',   'UPDATE'),
	('dbo.ZUTRITTSDATEN',        'INSERT'),
	('dbo.FLAGS',                'SELECT'),
	('dbo.FLAGS',                'UPDATE'),
	('dbo.AUSWEISWARTESCHLANGE', 'SELECT'),
	('dbo.AUSWEISWARTESCHLANGE', 'DELETE'),
	('dbo.EREIGNIS',             'INSERT')
) AS v(tbl, perm)`

	started := time.Now()
	rows, err := s.db.QueryContext(checkCtx, q)
	if err != nil {
		s.traceSQL("VerifySchema", q, started, 0, err)
		return nil, fmt.Errorf("verify timeaccess schema: %w", err)
	}
	defer func() { _ = rows.Close() }()

	specs := requiredTimeAccessTableSpecs()
	byTable := make(map[string]*TableCheck, len(specs))
	out := make([]TableCheck, len(specs))
	for i, spec := range specs {
		out[i] = TableCheck{
			Table:    spec.table,
			Required: append([]string(nil), spec.perms...),
		}
		byTable[spec.table] = &out[i]
	}

	for rows.Next() {
		var tbl, perm string
		var existsInt, permInt int
		if err := rows.Scan(&tbl, &perm, &existsInt, &permInt); err != nil {
			return nil, fmt.Errorf("scan schema check: %w", err)
		}
		tc, ok := byTable[tbl]
		if !ok {
			continue
		}
		if existsInt != 0 {
			tc.Exists = true
		}
		if existsInt == 0 {
			tc.Error = "table not found"
		} else if permInt == 0 {
			tc.Missing = append(tc.Missing, perm)
		}
	}
	if err := rows.Err(); err != nil {
		s.traceSQL("VerifySchema", q, started, int64(len(out)), err)
		return nil, fmt.Errorf("iterate schema checks: %w", err)
	}
	s.traceSQL("VerifySchema", q, started, int64(len(out)), nil)
	for i := range out {
		out[i].OK = out[i].Exists && len(out[i].Missing) == 0 && out[i].Error == ""
	}
	return out, nil
}

func (s *MSSQLStore) probeBadgeSchema(ctx context.Context) (bool, bool, bool, bool, bool, error) {
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaProbed {
		return s.hasVorname, s.hasEmail, s.hasWebUser, s.hasFirmen, s.hasAccessGroups, nil
	}
	var v, e, w, f, zg int
	const probeQ = `SELECT
		CASE WHEN COL_LENGTH('dbo.PERSONAL', 'PEVNAME') IS NOT NULL THEN 1 ELSE 0 END,
		CASE WHEN COL_LENGTH('dbo.PERSONAL', 'PEMAIL') IS NOT NULL THEN 1 ELSE 0 END,
		CASE WHEN OBJECT_ID('dbo.WEBBENUTZER', 'U') IS NOT NULL
		      AND COL_LENGTH('dbo.WEBBENUTZER', 'WBFINR') IS NOT NULL
		      AND COL_LENGTH('dbo.WEBBENUTZER', 'WBPENR') IS NOT NULL
		      AND COL_LENGTH('dbo.WEBBENUTZER', 'WBNAME') IS NOT NULL
		      AND HAS_PERMS_BY_NAME('dbo.WEBBENUTZER', 'OBJECT', 'SELECT') = 1
		     THEN 1 ELSE 0 END,
		CASE WHEN OBJECT_ID('dbo.FIRMEN', 'U') IS NOT NULL
		      AND COL_LENGTH('dbo.FIRMEN', 'FINR') IS NOT NULL
		      AND COL_LENGTH('dbo.FIRMEN', 'FINAME') IS NOT NULL
		      AND HAS_PERMS_BY_NAME('dbo.FIRMEN', 'OBJECT', 'SELECT') = 1
		     THEN 1 ELSE 0 END,
		CASE WHEN OBJECT_ID('dbo.ZUTRITTSGRUPPEN', 'U') IS NOT NULL
		      AND COL_LENGTH('dbo.ZUTRITTSGRUPPEN', 'ZGLNR') IS NOT NULL
		      AND COL_LENGTH('dbo.ZUTRITTSGRUPPEN', 'ZGNAME') IS NOT NULL
		      AND HAS_PERMS_BY_NAME('dbo.ZUTRITTSGRUPPEN', 'OBJECT', 'SELECT') = 1
		     THEN 1 ELSE 0 END`
	started := time.Now()
	err := s.db.QueryRowContext(ctx, probeQ).Scan(&v, &e, &w, &f, &zg)
	s.traceSQL("ProbeBadgeSchema", probeQ, started, 1, err)
	if err != nil {
		return false, false, false, false, false, fmt.Errorf("probe badge directory schema: %w", err)
	}
	s.hasVorname = v != 0
	s.hasEmail = e != 0
	s.hasWebUser = w != 0
	s.hasFirmen = f != 0
	s.hasAccessGroups = zg != 0
	s.schemaProbed = true
	return s.hasVorname, s.hasEmail, s.hasWebUser, s.hasFirmen, s.hasAccessGroups, nil
}

// LoadBadgeDirectory queries dbo.PERSONAL (and optionally dbo.WEBBENUTZER,
// dbo.FIRMEN, and dbo.ZUTRITTSGRUPPEN when present and readable) to return
// badge-to-user mappings including first name, email, portal login, company
// name, and access-group name.
func (s *MSSQLStore) LoadBadgeDirectory(ctx context.Context) ([]BadgeDirectoryEntry, error) {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	hasVorname, hasEmail, hasWebUser, hasFirmen, hasAccessGroups, err := s.probeBadgeSchema(qCtx)
	if err != nil {
		return nil, err
	}

	firstExpr := "''"
	if hasVorname {
		firstExpr = "COALESCE(P1.PEVNAME, '')"
	}
	emailExpr := "''"
	if hasEmail {
		emailExpr = "COALESCE(P1.PEMAIL, '')"
	}
	loginExpr := "''"
	webJoin := ""
	if hasWebUser {
		loginExpr = "COALESCE(W.WBNAME, '')"
		webJoin = "OUTER APPLY (SELECT TOP 1 WBNAME FROM dbo.WEBBENUTZER W0 WHERE W0.WBFINR = P1.PEFINR AND W0.WBPENR = P1.PENR ORDER BY W0.WBAKTIV DESC, W0.WBNAME) W"
	}
	companyExpr := "''"
	firmenJoin := ""
	if hasFirmen {
		companyExpr = "COALESCE(F.FINAME, '')"
		firmenJoin = "OUTER APPLY (SELECT TOP 1 FINAME FROM dbo.FIRMEN F0 WHERE F0.FINR = P1.PEFINR AND F0.FIGUELTIG <= GETDATE() ORDER BY F0.FIGUELTIG DESC) F"
	}
	groupNameExpr := "''"
	groupJoin := ""
	if hasAccessGroups {
		groupNameExpr = "COALESCE(ZG.ZGNAME, '')"
		groupJoin = "LEFT JOIN dbo.ZUTRITTSGRUPPEN ZG ON ZG.ZGLNR = P1.PEZUTRITT"
	}

	q := fmt.Sprintf(`SELECT
		P1.PEFINR,
		%s,
		P1.PENR,
		COALESCE(CONVERT(varchar(32), CAST(P1.PEAUSWEIS AS bigint)), ''),
		COALESCE(CONVERT(varchar(16), P1.PEFOLGE), ''),
		COALESCE(P1.PENAME, ''),
		%s,
		%s,
		%s,
		COALESCE(CONVERT(varchar(16), P1.PEZUTRITT), ''),
		%s
	FROM dbo.PERSONAL P1
	%s
	%s
	%s
	WHERE P1.PEGUELTIG_AB = (
		SELECT MAX(P2.PEGUELTIG_AB) FROM dbo.PERSONAL P2
		WHERE P2.PEFINR = P1.PEFINR AND P2.PENR = P1.PENR AND P2.PEGUELTIG_AB <= GETDATE()
	)
	ORDER BY P1.PEFINR, P1.PENR`, companyExpr, firstExpr, emailExpr, loginExpr, groupNameExpr, webJoin, firmenJoin, groupJoin)

	started := time.Now()
	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		s.traceSQL("LoadBadgeDirectory", q, started, 0, err)
		return nil, fmt.Errorf("query badge directory: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []BadgeDirectoryEntry
	for rows.Next() {
		var e BadgeDirectoryEntry
		var penr float64
		if err := rows.Scan(
			&e.CompanyID,
			&e.CompanyName,
			&penr,
			&e.BadgeID,
			&e.SequenceNo,
			&e.DisplayName,
			&e.FirstName,
			&e.Email,
			&e.LoginName,
			&e.AccessGroup,
			&e.AccessGroupName,
		); err != nil {
			return nil, fmt.Errorf("scan badge directory: %w", err)
		}
		empNo, err := safeFloatToInt(penr)
		if err != nil {
			return nil, fmt.Errorf("invalid PENR %v: %w", penr, err)
		}
		e.EmployeeNo = empNo
		e.CompanyName = strings.TrimSpace(e.CompanyName)
		e.BadgeID = strings.TrimSpace(e.BadgeID)
		e.DisplayName = strings.TrimSpace(e.DisplayName)
		e.FirstName = strings.TrimSpace(e.FirstName)
		e.Email = strings.TrimSpace(e.Email)
		e.LoginName = strings.TrimSpace(e.LoginName)
		e.AccessGroup = strings.TrimSpace(e.AccessGroup)
		e.AccessGroupName = strings.TrimSpace(e.AccessGroupName)
		e.SequenceNo = strings.TrimSpace(e.SequenceNo)
		e.Active = e.BadgeID != "" && e.BadgeID != "0"
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		s.traceSQL("LoadBadgeDirectory", q, started, int64(len(out)), err)
		return nil, err
	}
	s.traceSQL("LoadBadgeDirectory", q, started, int64(len(out)), nil)
	if adIdx := s.adCache.Get(ctx); adIdx != nil {
		for i := range out {
			out[i].ADUsername = matchADBadgeUser(adIdx, out[i])
		}
	}
	return out, nil
}
