#!/usr/bin/env bash
# Dev-only smoke driver: exercises the full mock escrow loop against the deployed
# payment-service (InternalPaymentService) and verifies the ledger balances.
# Also publishes EscrowHeld to NATS so you can watch gig-service's payment-events
# consumer pick it up cross-service (tail: kubectl -n vihi logs deploy/gig-service -f).
#
# Usage: CTX=vihi-dev-k3s ./scripts/dev-mock-loop.sh
# Requires: kubectl (context access), grpcurl, jq, uuidgen.
set -uo pipefail
CTX="${CTX:-vihi-dev-k3s}"
NS="${NS:-vihi}"
LPORT="${LPORT:-18025}"

uid() { uuidgen | tr 'A-Z' 'a-z'; }
BOOKING=$(uid); GIG=$(uid); PAYER=$(uid); PAYEE=$(uid); WF=$(uid)
SVC=500000        # provider price (paisa) = INR 5000
FEE=50000         # 10% platform fee
echo "booking=$BOOKING service=$SVC fee=$FEE (customer pays $((SVC+FEE)))"

echo "==> port-forward payment-service :$LPORT"
kubectl --context="$CTX" -n "$NS" port-forward deploy/payment-service "$LPORT:8025" >/tmp/pf-mockloop.log 2>&1 &
PF=$!; trap 'kill $PF 2>/dev/null' EXIT; sleep 4
ADDR="localhost:$LPORT"
call() { grpcurl -plaintext -d "$2" "$ADDR" "payment.v1.InternalPaymentService/$1"; }

echo "==> 1. CreateAdvanceIntent"
R=$(call CreateAdvanceIntent "{\"idempotencyKey\":\"$(uid)\",\"bookingId\":\"$BOOKING\",\"gigId\":\"$GIG\",\"payerId\":\"$PAYER\",\"payeeId\":\"$PAYEE\",\"serviceAmountMinor\":\"$SVC\",\"platformFeeMinor\":\"$FEE\",\"currency\":\"INR\",\"workflowInstanceId\":\"$WF\"}")
echo "$R" | jq -c '{status:.payment.status, amount:.payment.amountMinor, checkout:.checkoutHandle}'
PID=$(echo "$R" | jq -r '.payment.id')
echo "    payment_id=$PID"

echo "==> 2. ConfirmEscrow (mock instant -> HELD, publishes EscrowHeld to NATS)"
call ConfirmEscrow "{\"idempotencyKey\":\"$(uid)\",\"paymentId\":\"$PID\",\"checkoutReturnToken\":\"mock-return-token\"}" | jq -c '{status:.payment.status}'

echo "==> 3. ReleaseEscrow (split: net->pro, fee->platform)"
call ReleaseEscrow "{\"idempotencyKey\":\"$(uid)\",\"bookingId\":\"$BOOKING\",\"platformFeeMinor\":\"$FEE\"}" | jq -c '{status:.payout.status, gross:.payout.grossMinor, fee:.payout.platformFeeMinor, net:.payout.netMinor}'

echo "==> 4. GetPaymentDetailForReview (ledger must balance; platform_revenue==fee)"
D=$(call GetPaymentDetailForReview "{\"paymentId\":\"$PID\"}")
echo "$D" | jq -c '{payment_status:.payment.status, payouts:[.payouts[]?.status]}'
echo "    ledger entries:"; echo "$D" | jq -r '.ledger[]? | "      \(.account) \(.direction) \(.amountMinor) [\(.entryType)]"'
echo "    ledger signed sum (must be 0):"
echo "$D" | jq '[.ledger[]? | (if .direction=="credit" then 1 else -1 end) * (.amountMinor|tonumber)] | add // 0'
echo "    platform_revenue credit (must == fee=$FEE):"
echo "$D" | jq '[.ledger[]? | select(.account=="platform_revenue" and .direction=="credit") | (.amountMinor|tonumber)] | add // 0'
echo "==> done. (watch gig consumer: kubectl --context=$CTX -n $NS logs deploy/gig-service --since=2m | grep -i escrow)"
