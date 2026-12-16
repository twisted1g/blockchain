import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { deriveKeys, digest, fromHex, hex, MAX_INT64 } from '../src/crypto.ts'
import { ownershipProof, readValidatorKey, signStake, stakingSigningBytes, validatorId, VALIDATOR_KEY_HEADER } from '../src/staking-crypto.ts'
import { validateStake } from '../src/staking.ts'
import type { StakingState } from '../src/api.ts'

const vector = JSON.parse(readFileSync(new URL('../../internal/pos/testdata/staking-browser-v3.json', import.meta.url), 'utf8')) as Record<string, string>

test('browser bond and unbond match Go v3 signatures and ownership domain', async () => {
  const wallet = deriveKeys(fromHex(vector.walletSeed!))
  const validator = deriveKeys(fromHex(vector.validatorSeed!))
  const key = hex(validator.publicKey)
  assert.equal(validatorId(key), vector.validatorId)
  for (const kind of ['bond', 'unbond'] as const) {
    const tx = { chainId: vector.chainId!, kind, publicKey: wallet.publicKey, validatorPublicKey: key, amount: kind === 'bond' ? 125n : 25n, nonce: kind === 'bond' ? 0n : 1n,
      ...(kind === 'bond' ? { ownershipProof: ownershipProof(vector.networkId!, wallet.publicKey, key, validator.secretKey, false) } : {}) }
    assert.equal(await digest(stakingSigningBytes(tx)), vector[kind + 'BodyHash'])
    assert.equal(await digest(signStake(tx, wallet.secretKey, false)), vector[kind + 'Hash'])
    if (kind === 'bond') {
      const changed = { ...tx, ownershipProof: ownershipProof('ff'.repeat(32), wallet.publicKey, key, validator.secretKey, false) }
      assert.notEqual(await digest(stakingSigningBytes(changed)), vector.bondBodyHash)
    }
  }
  wallet.secretKey.fill(0); validator.secretKey.fill(0)
})

test('validator file role, amounts, pending state and minimum remainder are enforced', () => {
  const file = new Uint8Array(VALIDATOR_KEY_HEADER.length + 32)
  file.set(VALIDATOR_KEY_HEADER); file.set(fromHex(vector.validatorSeed!), VALIDATOR_KEY_HEADER.length)
  const keys = readValidatorKey(file)
  file[0] = file[0]! ^ 1
  assert.throws(() => readValidatorKey(file))
  assert.throws(() => readValidatorKey(new Uint8Array(32)))
  const key = hex(keys.publicKey)
  const state: StakingState = { chain_id: 'test', network_id: 'ff'.repeat(32), height: 7n, effective_height: 8n, minimum_stake: 100n, activation_delay: 2n, validators: [] }
  assert.throws(() => validateStake(state, vector.owner!, key, 'bond', 99n, 1000n), /Минимальный/)
  validateStake(state, vector.owner!, key, 'bond', 100n, 1000n)
  const entry = { id: validatorId(key), public_key: key, owner: vector.owner!, active_stake: 125n, voting_power: 125n, pending_kind: 0, pending_amount: 0n, activation_height: 0n }
  state.validators = [entry]
  validateStake(state, vector.owner!, key, 'unbond', 25n, 1000n)
  validateStake(state, vector.owner!, key, 'unbond', 125n, 1000n)
  assert.throws(() => validateStake(state, vector.owner!, key, 'unbond', 26n, 1000n), /Остаток/)
  assert.throws(() => validateStake(state, '00'.repeat(32), key, 'bond', 100n, 1000n), /другому/)
  entry.pending_kind = 1
  assert.throws(() => validateStake(state, vector.owner!, key, 'bond', 100n, 1000n), /Дождитесь/)
  assert.throws(() => stakingSigningBytes({ chainId: 'test', kind: 'unbond', publicKey: keys.publicKey, validatorPublicKey: key, amount: MAX_INT64 + 1n, nonce: 0n }))
  keys.secretKey.fill(0)
})
