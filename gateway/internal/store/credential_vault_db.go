package store

// 凭证密文落 PostgreSQL（2026-12-01）。
//
// 背景：凭证保险库原本只写 runtime/credentials_vault.json，而 /app/runtime 未挂
// 卷，每次重建容器即被清空，表现为"每次部署都要重新配置交易所 API"。
// 现改为 PG 为准、文件为次级副本：主密钥仍只存在于 VAULT_MASTER_KEY 或
// runtime/.vault_key，绝不入库；PG 里只有 AES-GCM 密文。

import (
	"log"
	"time"
)

const vaultCredTable = "xt_credential_vault"

// ensureVaultTable 建凭证表（幂等）。
func ensureVaultTable() error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS ` + vaultCredTable + ` (
		alias TEXT PRIMARY KEY,
		exchange TEXT NOT NULL DEFAULT '',
		encrypted TEXT NOT NULL,
		updated_at BIGINT NOT NULL DEFAULT 0
	)`)
	return err
}

// LoadFromDB 用 PG 中的密文覆盖内存条目；返回是否读到数据。
func (v *CredentialVault) LoadFromDB() (bool, error) {
	if db == nil {
		return false, nil
	}
	if err := ensureVaultTable(); err != nil {
		return false, err
	}
	rows, err := db.Query(`SELECT alias, exchange, encrypted FROM ` + vaultCredTable)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	loaded := make(map[string]*EncryptedCredential)
	for rows.Next() {
		var alias, exchange, encrypted string
		if err := rows.Scan(&alias, &exchange, &encrypted); err != nil {
			return false, err
		}
		loaded[alias] = &EncryptedCredential{Alias: alias, Exchange: exchange, Encrypted: encrypted}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(loaded) == 0 {
		return false, nil
	}
	v.mu.Lock()
	v.entries = loaded
	v.mu.Unlock()
	return true, nil
}

// SaveToDB 把内存条目整体同步到 PG（upsert；已移除的 alias 同步删除）。
func (v *CredentialVault) SaveToDB() error {
	if db == nil {
		return nil
	}
	if err := ensureVaultTable(); err != nil {
		return err
	}
	v.mu.RLock()
	entries := make([]EncryptedCredential, 0, len(v.entries))
	for _, e := range v.entries {
		entries = append(entries, *e)
	}
	v.mu.RUnlock()

	keep := make(map[string]bool, len(entries))
	now := time.Now().UnixMilli()
	for _, e := range entries {
		keep[e.Alias] = true
		if _, err := db.Exec(`INSERT INTO `+vaultCredTable+` (alias, exchange, encrypted, updated_at)
			VALUES ($1,$2,$3,$4)
			ON CONFLICT(alias) DO UPDATE SET exchange=excluded.exchange, encrypted=excluded.encrypted, updated_at=excluded.updated_at`,
			e.Alias, e.Exchange, e.Encrypted, now); err != nil {
			return err
		}
	}
	rows, err := db.Query(`SELECT alias FROM ` + vaultCredTable)
	if err != nil {
		return err
	}
	stale := make([]string, 0)
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			rows.Close()
			return err
		}
		if !keep[alias] {
			stale = append(stale, alias)
		}
	}
	rows.Close()
	for _, alias := range stale {
		if _, err := db.Exec(`DELETE FROM `+vaultCredTable+` WHERE alias=$1`, alias); err != nil {
			return err
		}
	}
	return nil
}

// SyncVaultWithDB 启动期调用：PG 有密文则以 PG 为准；PG 为空则把文件里
// 已有密文迁移进 PG（老部署升级路径）。
func SyncVaultWithDB() {
	if db == nil {
		return
	}
	v := GetVault()
	ok, err := v.LoadFromDB()
	if err != nil {
		log.Printf("[vault] 从 PostgreSQL 载入证书失败: %v", err)
		return
	}
	if ok {
		log.Printf("[vault] 已从 PostgreSQL 载入 %d 条加密凭证", len(v.List()))
		return
	}
	if n := len(v.List()); n > 0 {
		if err := v.SaveToDB(); err != nil {
			log.Printf("[vault] 迁移凭证到 PostgreSQL 失败: %v", err)
			return
		}
		log.Printf("[vault] 已把 %d 条加密凭证迁移到 PostgreSQL", n)
	}
}
