#!/usr/bin/env bash
# Month-to-date cost from Cost Explorer (read-only). Laptop only.
set -euo pipefail
export LC_ALL=C # "0.00", not the locale's "0,00"

start="$(date +%Y-%m-01)"
end="$(date -d tomorrow +%Y-%m-%d)"
project="${PROJECT_TAG:-cx-case-pipeline}"

query() { # optional extra args (filter)
  aws ce get-cost-and-usage --region us-east-1 \
    --time-period "Start=$start,End=$end" --granularity MONTHLY --metrics UnblendedCost \
    --query 'ResultsByTime[].Total.UnblendedCost.Amount' --output text "$@"
}

sum() { awk '{s=0; for (i=1;i<=NF;i++) if ($i!="None") s+=$i; if (s > -0.005 && s < 0.005) s = 0; printf "%.2f", s}'; }

tagged="$(query --filter "{\"Tags\":{\"Key\":\"project\",\"Values\":[\"$project\"]}}" | sum)"
total="$(query | sum)"

echo "Period: $start to $end (month to date)"
echo "Project ($project): US\$ $tagged"
echo "Account total:      US\$ $total"
if [ "$tagged" = "0.00" ]; then
  echo "Note: no cost under tag project=$project. The 'project' cost-allocation tag must be activated in Billing"
  echo "      (and Cost Explorer lags ~24 h after resources are created)."
fi
