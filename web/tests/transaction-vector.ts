import { readFileSync } from 'node:fs'

export const transactionVector: {
  seed: string
  chainId: string
  recipient: string
  amount: string
  nonce: string
  address: string
  messageHash: string
  transactionHash: string
} = JSON.parse(readFileSync(
  new URL('../../internal/ledger/testdata/transaction-v2.json', import.meta.url),
  'utf8',
))
