## 0. Access the environment

```sh
oc login --web https://api.okd4.teh-1.snappcloud.io:6443
oc project omid-shahrakhaei-onboarding
```

See what you can reach:

```sh
oc get projects
oc project -q 
```

## 1. Create the Secret

Not `oc apply -f deploy/secret.yaml` — that file holds placeholders and
would overwrite real credentials. Generate them instead; they never touch
the filesystem.

```sh
oc create secret generic url-shortener-secret \
  --from-literal=postgres-password="$(openssl rand -base64 24)" \
  --from-literal=redis-password="$(openssl rand -base64 24)"
```

## 2. Datastores

```sh
oc apply -f deploy/postgres.yaml
oc apply -f deploy/redis.yaml
oc rollout status statefulset/postgres
oc rollout status statefulset/redis
```

Both must be Running before the app's migrate initContainer can connect.

## 3. Build and push the image

The internal registry is only routable from inside the cluster, so the build
happens there. A binary build uploads this directory as the build context.

```sh
oc new-build --binary --strategy=docker --name=url-shortener
oc start-build url-shortener --from-dir=. --follow
```

The build pushes to
`image-registry.openshift-image-registry.svc:5000/omid-shahrakhaei-onboarding/url-shortener:latest`,
which is what `deploy/app.yaml` references.

Confirm:

```sh
oc get is url-shortener
```

If your buddy gives you an externally reachable registry instead, the
equivalent is `docker build`, `docker tag`, `docker push`, and then updating
the two `image:` lines in `deploy/app.yaml`.

## 4. Deploy

```sh
oc apply -f deploy/configmap.yaml
oc apply -f deploy/app.yaml
oc rollout status deployment/url-shortener
```

Check the generated hostname matches `APP_SERVER_BASE_URL` in the ConfigMap —
if it does not, the short links the API returns will point somewhere that
does not exist:

```sh
oc get route url-shortener -o jsonpath='{.spec.host}'; echo
```

Smoke test:

```sh
HOST=$(oc get route url-shortener -o jsonpath='{.spec.host}')
curl -s "https://$HOST/health"
curl -s -X POST "https://$HOST/api/v1/urls" \
  -H 'Content-Type: application/json' \
  -d '{"url":"https://snapp.ir"}'
curl -si "https://$HOST/<code from above>" | head -1    # expect 302
```

## 5. Update a ConfigMap and apply the change

A ConfigMap consumed through `envFrom` is read once, at container start.
Editing it changes nothing until the pods restart — this is the step people
get wrong.

```sh
oc edit configmap url-shortener-config
oc rollout restart deployment/url-shortener
oc rollout status deployment/url-shortener
oc logs -l app=url-shortener --tail=20
```

Same thing non-interactively:

```sh
oc patch configmap url-shortener-config \
  --type merge -p '{"data":{"APP_LOG_LEVEL":"debug"}}'
oc rollout restart deployment/url-shortener
```

## Teardown

```sh
oc delete -f deploy/app.yaml -f deploy/redis.yaml -f deploy/postgres.yaml
oc delete secret url-shortener-secret
oc delete configmap url-shortener-config
oc delete bc,is url-shortener
# PVCs outlive the StatefulSets, and ceph-rbd reclaims on delete —
# this destroys the data.
oc delete pvc -l app=postgres -l app=redis
```