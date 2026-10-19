package admincommand

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
)

// Execute serializes retries across instances. The owner mutation and its
// immutable receipt commit together; a failed receipt rolls back the mutation.
// Inputs/results are typed, enum-only DTOs supplied by the owning usecase.
func Execute(ctx context.Context, tx pgx.Tx, actor Actor, key, target, kind, purpose string, input any, mutate func() (any, error)) (json.RawMessage, error) {
	if !ValidID(actor.Subject) || !ValidID(actor.Session) || !ValidID(key) || !ValidID(target) {
		return nil, ErrInvalid
	}
	payload, err := json.Marshal(struct {
		Target, Kind, Purpose string
		Input                 any
	}{target, kind, purpose, input})
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(payload)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, actor.Subject+":"+key); err != nil {
		return nil, err
	}
	var oldHash, result []byte
	err = tx.QueryRow(ctx, `SELECT request_hash,result FROM public.customer_management_commands WHERE operator_subject_id=$1::uuid AND idempotency_key=$2::uuid`, actor.Subject, key).Scan(&oldHash, &result)
	if err == nil {
		if !bytes.Equal(oldHash, hash[:]) {
			return nil, ErrConflict
		}
		return json.RawMessage(result), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	out, err := mutate()
	if err != nil {
		return nil, err
	}
	result, err = json.Marshal(out)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO public.customer_management_commands(operator_subject_id,session_jti,idempotency_key,target_id,command,purpose,request_hash,result) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7,$8::jsonb)`, actor.Subject, actor.Session, key, target, kind, purpose, hash[:], result)
	return json.RawMessage(result), err
}
