# The go-steer-surveyor GitHub App: setup for shadow mode

Status: App created 2026-11-29: App ID `5971919`, installation `186972843`
(go-steer, core-agent). Its permissions match step 1, and both secrets are
in Secret Manager. Cloud setup (step 5) and the webhook (step 6) are next.

This is the runbook for the App surveyor reviews pull requests as, and
the Google Cloud pieces its service runs on. It follows
[DESIGN.md](./DESIGN.md) §3 (architecture), §6.4 (permissions) and §9
(rollout). The first stage is **shadow mode on core-agent**:
- surveyor reviews every PR;
- it posts its findings as a comment-only review;
- its `surveyor` check always ends neutral, so it never blocks, approves
  or requests changes.

Steps 1 to 4 and 6 are the maintainer's; step 5 is surveyor's own setup,
run once the maintainer approves it.

## 1. Create the App (maintainer, about 10 minutes)

GitHub → go-steer organization settings → Developer settings → GitHub
Apps → New GitHub App.

- **Name:** `go-steer-surveyor`
- **Homepage URL:** `https://github.com/go-steer/surveyor`
- **Webhook:** uncheck **Active** for now, and leave the URL and secret
  empty. Step 6 turns it on once the service is running.
- **Where can this App be installed:** Only on this account.

**Repository permissions:**

| Permission | Access | Why |
|---|---|---|
| Pull requests | Read and write | Read the PR and post a review with inline comments |
| Checks | Read and write | Create and update the `surveyor` check run |
| Contents | Read | Fetch the PR's commits to review them. Raised to write only if GitHub requires it for surveyor's approval to count; that's DESIGN.md §10.2, tested before enforce mode, not needed for shadow |
| Metadata | Read | Required by GitHub |
| Everything else | **No access** | No administration, workflows, issues, actions, secrets, environments or deployments. With these permissions surveyor can't push, can't touch rulesets or branch protection, and can't edit workflow files, even if its token leaked |

**Organization and account permissions:** none.

**Events:** GitHub won't let you choose events while the webhook is
inactive, so they are chosen in step 6.

## 2. Install it (maintainer)

On the App's page, choose Install App → go-steer → **Only select
repositories** → `core-agent`. Add repos one at a time as the rollout
reaches them: `shipmind`, then `k8s-lookout`.

## 3. Store the private key and webhook secret (maintainer)

Enable the Secret Manager API before creating either secret:

```sh
gcloud services enable secretmanager.googleapis.com --project go-steer-drydock
```

On the App's settings page, choose **Generate a private key**. This
downloads a `.pem` file. Upload it to Secret Manager in `go-steer-drydock`,
then delete the local copy only after the upload succeeds:

```sh
key_file="$HOME/Downloads/surveyor-app.pem" # Replace with the downloaded path.
gcloud secrets create surveyor-app-key --project go-steer-drydock \
  --replication-policy=automatic --data-file="$key_file" &&
  rm -- "$key_file"
```

Generate 32 random bytes as 64 hex characters. Command substitution strips
the trailing newline, and `printf` sends the value to Secret Manager without
adding it back:

```sh
(
  webhook_secret=$(openssl rand -hex 32) &&
    printf '%s' "$webhook_secret" | gcloud secrets create surveyor-webhook-secret \
      --project go-steer-drydock --replication-policy=automatic --data-file=-
)
```

Only the service's runtime identity (step 5) gets standing read access to
these two secrets. For step 6, have an authorized IAM administrator grant the
maintainer's Google identity `roles/secretmanager.secretAccessor` on
`surveyor-webhook-secret` only. The administrator must remove that grant as
soon as the maintainer sets the GitHub webhook secret or stops the attempt.
The maintainer needs no read grant on `surveyor-app-key`.

## 4. Send the IDs (maintainer)

Send surveyor's operator these two values. Neither is secret.

- **App ID:** shown on the App's settings page under "About".
- **Installation ID:** the number at the end of the URL on Organization
  settings → GitHub Apps → go-steer-surveyor → Configure, for example
  `…/settings/installations/12345678`.

**Prerequisite for step 5:** Wait until the `surveyor serve` service and its
`deploy/` manifests are available. Step 5 cannot be completed without them;
do not start provisioning cloud resources until both are available.

## 5. Cloud setup (run once the maintainer approves)

Everything lives in `go-steer-drydock`. The cluster is GKE Autopilot, so
it is billed per running pod: a few dollars a day with one small pod
waiting for webhooks, plus Vertex AI usage per review.

```sh
P=go-steer-drydock R=us-central1
gcloud services enable container.googleapis.com artifactregistry.googleapis.com \
  aiplatform.googleapis.com secretmanager.googleapis.com --project $P

# Runtime identity for the service (Workload Identity, no keys).
gcloud iam service-accounts create surveyor-runtime --project $P \
  --display-name "surveyor service"
SA=surveyor-runtime@$P.iam.gserviceaccount.com
gcloud projects add-iam-policy-binding $P --member serviceAccount:$SA \
  --role roles/aiplatform.user
for s in surveyor-app-key surveyor-webhook-secret; do
  gcloud secrets add-iam-policy-binding $s --project $P \
    --member serviceAccount:$SA --role roles/secretmanager.secretAccessor
done

# Results history: one JSON per review, for comparing shadow-mode findings
# with what was fixed.
gcloud storage buckets create gs://$P-surveyor-results --project $P --location $R \
  --uniform-bucket-level-access
gcloud storage buckets add-iam-policy-binding gs://$P-surveyor-results \
  --member serviceAccount:$SA --role roles/storage.objectAdmin

# Images and cluster.
gcloud artifacts repositories create surveyor --project $P --location $R \
  --repository-format docker
gcloud container clusters create-auto surveyor --project $P --region $R

# Bind the Kubernetes service account to the runtime identity.
gcloud iam service-accounts add-iam-policy-binding $SA --project $P \
  --role roles/iam.workloadIdentityUser \
  --member "serviceAccount:$P.svc.id.goog[surveyor/surveyor]"
```

Then deploy `surveyor serve` with the manifests in `deploy/`, which come
with the service, and expose it on an HTTPS URL for the webhook.

## 6. Turn on the webhook (maintainer, after step 5)

On the App's settings page:
1. **Webhook URL:** the URL surveyor's operator sends after the deploy.
2. **Webhook secret:** use the temporary read grant described in step 3
   to retrieve the value once:

   ```sh
   gcloud secrets versions access latest --secret surveyor-webhook-secret \
     --project go-steer-drydock
   ```

   Paste it directly into the field. After saving, have the IAM administrator
   remove the temporary grant. Have them remove it if you abandon setup, too.
3. Check **Active**, then under **Subscribe to events** check:
   - **Pull request:** delivers opened, synchronize, reopened and ready for
     review.
   - **Check run:** for "re-run" on the `surveyor` check.
   - **Pull request review, Pull request review comment, Pull request
     review thread:** recorded (not acted on) so shadow mode can measure
     which comments, surveyor's and CodeRabbit's, were replied to,
     resolved or fixed.

   `issue_comment` (for `@surveyor` commands) is left out until commands
   exist.
4. Save. GitHub sends a ping; the App's "Advanced" tab shows whether the
   service answered it.

## Shadow-mode behaviour

- Every non-draft PR in an installed repo gets one review per pushed head.
  A newer push cancels a review still running for an older one.
- **The review is a comment-only PR review:**
  - blocking findings inline;
  - pre-existing findings and nits summarised in the review body;
  - the computed outcome stated, but not acted on.
- **The `surveyor` check** ends neutral, with the outcome and coverage in
  its summary. It isn't a required check.
- **Results history:** each review's full result goes to the results
  bucket. After two to three weeks it's compared with what happened to
  each PR, and with CodeRabbit's advisory comments on the same PRs.
- **To start more quietly:** the service can be limited to PRs from
  chosen authors (for example, only the maintainer's) until the comments
  have earned trust.

## Revoking

- Remove a repository from the App installation to stop surveyor there.
- Remove the runtime identity's bindings or disable the Secret Manager
  versions to block future reads through those paths. A copied GitHub App
  private key remains valid until revoked in GitHub.
- If the key may have leaked, [suspend](https://docs.github.com/en/apps/maintaining-github-apps/suspending-a-github-app-installation)
  or uninstall each affected installation, then
  [delete the compromised key](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/managing-private-keys-for-github-apps#deleting-private-keys)
  in the App settings. GitHub requires a replacement key before deleting the
  only key. [Revoke any issued installation tokens you still hold](https://docs.github.com/en/rest/apps/installations#revoke-an-installation-access-token).
  Keep access blocked until any tokens you cannot revoke have expired
  (installation tokens expire one hour after issuance).
- Every secret read appears in Cloud Audit Logs, once Data Access logs are
  enabled for Secret Manager.
