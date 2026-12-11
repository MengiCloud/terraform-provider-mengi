#!/usr/bin/env python3
"""Stand-in for the Mengi worker on the acceptance-test stack.

Drives only resources whose name starts with `tfacc-`, through /internal/*
with the stack's service token, the way the worker does:

  deployment  pending|provisioning -> running   (a name containing "-fail" -> error;
              replicas 0 too: the API reports a deployment scaled to zero as running)
  deployment  deleting -> removed (GET answers 404)
  database    pending|provisioning -> running, with connection details   (a name containing
              "-fail" -> error)
  database    updating -> running   (a name containing "-stuck" stays updating, as when the
              worker's job is lost)
  database    deleting -> removed (GET answers 404)
  cluster     pending -> provisioning -> running, with a kubeconfig   (a name containing
              "-fail" -> error; "-stuck" stays pending)
  cluster     deleting -> removed
  cluster     a change of its settings (observed_generation < generation): every
              step is reported for the cluster's generation, as each job reports its
              own; an upgrade (status upgrading) goes in_progress -> completed with
              the cluster on the new version. Both fail while the cluster's server
              type starts with "fail"; a name containing "-lost" loses them all

Each change happens FAKEWORKER_STEP seconds (default 2) after the status was
first seen, so the provider's waits are exercised. Standard library only.
Environment: MENGI_API_URL, MENGI_API_KEY, MENGI_SERVICE_TOKEN.
"""
import json
import os
import time
import urllib.error
import urllib.request

API = os.environ["MENGI_API_URL"].rstrip("/")  # .../api/v1
ROOT = API.removesuffix("/api/v1")
KEY = os.environ["MENGI_API_KEY"]
SERVICE_TOKEN = os.environ["MENGI_SERVICE_TOKEN"]
STEP = float(os.environ.get("FAKEWORKER_STEP", "2"))
PREFIX = "tfacc-"
PAGE = 100
FAIL_MESSAGE = "fake worker: the image could not be pulled"
CLUSTER_FAIL_MESSAGE = "fake worker: the servers could not be created"
CHANGE_FAIL_MESSAGE = "fake worker: the change could not be applied"
# The steps a worker job reports for a change (backend services/cluster_updates);
# the backend ignores a report for a step the change does not have. The
# kubernetes step is settled by its upgrade request instead.
UPDATE_STEPS = ("autoscaling", "region_locations", "server_type", "registration")
KUBECONFIG = """apiVersion: v1
kind: Config
clusters:
- name: {name}
  cluster:
    server: https://{id}.tfacc.invalid:6443
contexts:
- name: {name}
  context:
    cluster: {name}
    user: admin
current-context: {name}
users:
- name: admin
  user: {{}}
"""
DATABASE_FAIL_MESSAGE = "fake worker: the database did not start"
EXTERNAL_HOST = "203.0.113.10"  # TEST-NET-3: documentation only, never routed

first_seen = {}


def call(method, url, body=None, service=False):
    headers = {"X-Service-Token": SERVICE_TOKEN} if service else {"Authorization": "Bearer " + KEY}
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()[:200]


def log(*parts):
    print(time.strftime("%H:%M:%S"), *parts, flush=True)


def due(key):
    """True once STEP seconds have passed since this (resource, state) was first seen."""
    return time.time() - first_seen.setdefault(key, time.time()) >= STEP


def listed(path, field):
    items, skip = [], 0
    while True:
        status, body = call("GET", f"{API}{path}?skip={skip}&limit={PAGE}")
        if status != 200:
            return items
        page = body[field]
        items += page
        if len(page) < PAGE:
            return items
        skip += PAGE


def drive_deployments():
    for d in listed("/deployments", "deployments"):
        if not d["name"].startswith(PREFIX) or not due((d["id"], d["status"], d["updated_at"])):
            continue
        internal = f"{ROOT}/internal/deployments/{d['id']}"
        if d["status"] in ("pending", "provisioning"):
            if "-fail" in d["name"]:
                body = {"status": "error", "error_message": FAIL_MESSAGE}
            else:
                body = {"status": "running"}
            log("deployment", d["name"], d["status"], "->", body["status"], call("PATCH", internal + "/status", body, True)[0])
        elif d["status"] == "deleting":
            log("deployment", d["name"], "removed", call("DELETE", internal, None, True)[0])


def database_running(d):
    """What the worker reports when a database runs: where to connect, as it names it."""
    if d["engine"] == "mysql":
        name = f"pxc-{d['id'][:8]}"  # a database ID makes too long a cluster name
        port, secret = 3306, f"{name}-secrets"
        host = f"{name}-pxc.db-{d['id']}.svc.cluster.local"
    else:
        port, secret = 5432, f"db-{d['id']}-app"
        host = f"db-{d['id']}-rw.db-{d['id']}.svc.cluster.local"
    body = {"status": "running", "connection_host": host, "connection_port": port, "connection_secret_name": secret}
    if d["external_access"]:
        body["external_host"] = EXTERNAL_HOST
    return body


def drive_databases():
    for d in listed("/databases", "databases"):
        if not d["name"].startswith(PREFIX) or not due((d["id"], d["status"], d["updated_at"])):
            continue
        internal = f"{ROOT}/internal/databases/{d['id']}"
        status = d["status"]
        if status in ("pending", "provisioning") and "-fail" in d["name"]:
            body = {"status": "error", "error_message": DATABASE_FAIL_MESSAGE}
        elif status in ("pending", "provisioning") or (status == "updating" and "-stuck" not in d["name"]):
            body = database_running(d)
        elif status == "deleting":
            log("database", d["name"], "removed", call("DELETE", internal, None, True)[0])
            continue
        else:
            continue
        body["expected_status"] = status
        log("database", d["name"], status, "->", body["status"], call("PATCH", internal + "/status", body, True)[0])


def changes_fail(c):
    return (c.get("server_type") or "").startswith("fail")


def provision_cluster(c, internal):
    if "-stuck" in c["name"]:
        return
    if "-fail" in c["name"]:
        body = {"status": "error", "error_message": CLUSTER_FAIL_MESSAGE}
        log("cluster", c["name"], c["status"], "-> error", call("PATCH", internal + "/status", body, True)[0])
    elif c["status"] == "pending":
        log("cluster", c["name"], "pending -> provisioning",
            call("PATCH", internal + "/status", {"status": "provisioning"}, True)[0])
    else:
        body = {"kubeconfig": KUBECONFIG.format(name=c["name"], id=c["id"]),
                "api_endpoint": f"https://{c['id']}.tfacc.invalid:6443", "pulumi_stack_name": "tfacc-" + c["id"]}
        log("cluster", c["name"], "provisioning -> running", call("PATCH", internal + "/provisioned", body, True)[0])


def settle_change(c, internal):
    failed = changes_fail(c)
    for step in UPDATE_STEPS:
        body = {"step": step, "generation": c["generation"], "succeeded": not failed}
        if failed:
            body["error_message"] = CHANGE_FAIL_MESSAGE
        call("POST", internal + "/update-results", body, True)
    log("cluster", c["name"], "generation", c["generation"], "failed" if failed else "applied")


def drive_upgrade(c, internal):
    status, upgrades = call("GET", f"{API}/clusters/{c['id']}/upgrades")
    if status != 200:
        return
    for u in upgrades:
        if u["kind"] != "kubernetes" or u["status"] not in ("approved", "in_progress") or not due((u["id"], u["status"])):
            continue
        upgrade = f"{ROOT}/internal/upgrade-requests/{u['id']}/status"
        if u["status"] == "approved":
            log("upgrade", c["name"], "-> in_progress", call("PATCH", upgrade, {"status": "in_progress"}, True)[0])
        elif changes_fail(c):
            call("PATCH", upgrade, {"status": "failed", "error_message": CHANGE_FAIL_MESSAGE}, True)
            body = {"status": "running", "status_message": None, "target_kubernetes_version": None}
            log("upgrade", c["name"], "-> failed", call("PATCH", internal + "/status", body, True)[0])
        else:
            body = {"kubernetes_version": u["to_version"], "status": "running", "target_kubernetes_version": None,
                    "upgrade_available": False, "upgrade_available_version": None}
            call("PATCH", internal + "/version", body, True)
            log("upgrade", c["name"], "->", u["to_version"], call("PATCH", upgrade, {"status": "completed"}, True)[0])


def drive_clusters():
    status, body = call("GET", f"{API}/clusters")
    if status != 200:
        return
    for c in body["clusters"]:
        if not c["name"].startswith(PREFIX):
            continue
        internal = f"{ROOT}/internal/clusters/{c['id']}"
        if c["status"] in ("pending", "provisioning") and due((c["id"], c["status"])):
            provision_cluster(c, internal)
        elif c["status"] == "deleting" and due((c["id"], c["status"])):
            log("cluster", c["name"], "removed", call("DELETE", internal, None, True)[0])
        elif "-lost" in c["name"]:
            continue
        elif c["status"] == "upgrading":
            drive_upgrade(c, internal)
        elif c["observed_generation"] < c["generation"] and due((c["id"], "generation", c["generation"])):
            settle_change(c, internal)


def main():
    log("fake worker up, step", STEP, "s")
    while True:
        for drive in (drive_deployments, drive_databases, drive_clusters):
            try:
                drive()
            except Exception as e:  # a test harness keeps going
                log(drive.__name__, "error:", e)
        time.sleep(0.5)


if __name__ == "__main__":
    main()
