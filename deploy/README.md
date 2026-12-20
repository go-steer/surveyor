# Deploying surveyor serve

Setup of the App and the Google Cloud resources is in
[docs/surveyor-app.md](../docs/surveyor-app.md). With those in place:

Every deployment is a tagged release: create the release first (see
[Releases](#releases)), then deploy from a clean checkout of its tag. The
image is built from the working tree but tagged with the commit SHA, so any
uncommitted or untracked file would ship under a SHA that doesn't contain
it.

```sh
test -z "$(git status --porcelain)" || { echo "commit, stash or remove local changes first"; exit 1; }
V=$(git describe --exact-match --tags --match 'v*' HEAD) || { echo "check out a release tag first"; exit 1; }
P=go-steer-drydock R=us-central1 TAG=$(git rev-parse --short HEAD)
IMAGE=$R-docker.pkg.dev/$P/surveyor/surveyor:$TAG

# Build and push with Cloud Build, or, if Cloud Build is unavailable to
# your account, build locally and push with a throwaway Docker config:
gcloud builds submit --project $P --region $R --tag $IMAGE .
#   docker build -t $IMAGE . && export DOCKER_CONFIG=$(mktemp -d)
#   gcloud auth print-access-token | docker login -u oauth2accesstoken --password-stdin https://$R-docker.pkg.dev
#   docker push $IMAGE && rm -rf "$DOCKER_CONFIG"
# Give the image its version tag too, however it was built:
gcloud artifacts docker tags add $IMAGE ${IMAGE%:*}:$V

# The webhook needs HTTPS. The Ingress uses a reserved global IP and a
# Google-managed certificate. Without a domain of our own, HOSTNAME is the
# IP's sslip.io name (it resolves to the IP).
gcloud compute addresses create surveyor-ip --global --project $P
IP=$(gcloud compute addresses describe surveyor-ip --global --project $P --format='value(address)')
HOSTNAME=${IP//./-}.sslip.io

gcloud container clusters get-credentials surveyor --project $P --region $R
render() { sed -e "s|IMAGE|$IMAGE|" -e "s|HOSTNAME|$HOSTNAME|" deploy/surveyor.yaml; }

# First deployment only: GKE does not support disabling HTTP on an Ingress
# with a Google-managed certificate until its load balancer is programmed,
# so the first apply leaves HTTP on.
render | sed '/kubernetes.io\/ingress.allow-http/d' | kubectl apply -f -
kubectl -n surveyor get managedcertificate surveyor -w   # wait for Active

# Then, and on every later deployment, apply the manifest as is (HTTP off),
# and wait until the new pod is serving:
render | kubectl apply -f -
kubectl -n surveyor rollout status deployment/surveyor --timeout=10m
```

The certificate takes 15 to 60 minutes to provision. Then
`https://$HOSTNAME/healthz` answers `ok`. `https://$HOSTNAME/webhook` is the
go-steer App's webhook URL (docs/surveyor-app.md step 6), and
`https://$HOSTNAME/webhook/<name>` that of any other App.

**Changing the Apps.** The Apps surveyor serves, with each one's mode,
approval repositories and authors, are in the `surveyor-apps` ConfigMap in
`deploy/surveyor.yaml` (docs/surveyor-app.md, "More than one
organisation"). surveyor reads it at start, and applying a changed
ConfigMap does not restart the pod, so restart it after the apply, when
no review is running:

```sh
render | kubectl apply -f -
kubectl -n surveyor rollout restart deployment/surveyor
kubectl -n surveyor rollout status deployment/surveyor --timeout=10m
```

## Releases

Each deployment is a release, and the release comes first: tag the commit
`vX.Y.Z`, then deploy from that tag (above). The image carries both the
version and the commit SHA. The manifest keeps the SHA, so `kubectl` shows
the exact commit that is running.

Once the change is merged, create the release at its commit:

```sh
# A version must be unused as a git tag and as an image tag, not only as a
# release: gh release create reuses an existing tag, wherever it points.
PR=NN        # the merged pull request being released
SHA=$(gh pr view $PR --repo go-steer/surveyor --json mergeCommit -q .mergeCommit.oid)
git fetch origin main && git merge-base --is-ancestor $SHA origin/main && git checkout --detach $SHA
P=go-steer-drydock R=us-central1
git ls-remote --tags origin 'v*'
gcloud artifacts docker tags list $R-docker.pkg.dev/$P/surveyor/surveyor --format='value(tag)' | grep '^v'
V=vX.Y.Z     # the next version missing from both lists
gh release create $V --repo go-steer/surveyor --target $SHA --generate-notes
git fetch --tags origin && git checkout $V   # then deploy, from the top
```

The `release tags` ruleset limits creating, moving and deleting `v*` tags
to repository admins, so the maintainer runs the `gh release create` step.
Agents hand over that command with `V` and the full `SHA` filled in, wait
until the tag exists, and then deploy it.

The one exception is a fix for a serious security bug, which may be
deployed from its merged commit before it's tagged: skip the `V=` check and
the `tags add` line, then right after, create the release at that commit
and run the `tags add` line with the new `V`.

Review state is in memory. A redeploy or restart interrupts running reviews:
their `surveyor` check ends as cancelled, "Interrupted"; re-run it from the
pull request's Checks tab to review that commit.

The go-steer App's `authors` is empty, so every author's PRs are reviewed.
A list of logins limits reviews to those authors. Leave it
empty in any repo that requires the `surveyor` check: other authors' PRs
would get no check and could never merge.
