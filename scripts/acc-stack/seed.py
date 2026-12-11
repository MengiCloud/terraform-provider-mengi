"""Seed the acceptance-test stack. Runs inside the backend container
(scripts/acc-stack.sh pipes it to `python -`).

Creates what the public API cannot create without a cloud: a test user with
its personal organization, a team organization it owns, an active verified
subscription on both (BILLING_ENABLED=false, so nothing is charged), and a
running Hetzner cluster in the team organization with no infrastructure
behind it. Prints one JSON line with the ids and a fresh API key."""
import asyncio
import json
import uuid
from datetime import datetime, timezone

from sqlalchemy import select

from app.database import async_session
from app.models.api_key import APIKey, generate_api_key, generate_key_prefix
from app.models.cluster import Cluster
from app.models.organization import Organization, OrganizationMember, OrganizationRole
from app.models.subscription import Subscription
from app.models.user import User
from app.routers.auth import hash_api_key
from app.services.organization_service import ensure_personal_organization

EMAIL = "tfacc@example.com"
TEAM_ID = uuid.UUID("7f0e0000-0000-4000-8000-0000000acc01")
TEAM_SLUG = "tfacc-team"
# The docs' examples read the cluster "prod-eu": the release dry run plans them
# against this stack (scripts/release/install-proof.sh).
CLUSTER_NAME = "prod-eu"


async def main():
    async with async_session() as db:
        user = (await db.execute(select(User).where(User.email == EMAIL))).scalar_one_or_none()
        if user is None:
            user = User(email=EMAIL, name="Terraform acceptance tests", is_active=True,
                        feature_flags={"backups": True})
            db.add(user)
            await db.flush()
        personal = await ensure_personal_organization(db, user)
        if await db.get(Organization, TEAM_ID) is None:
            db.add(Organization(id=TEAM_ID, name="Terraform acceptance tests", slug=TEAM_SLUG))
            await db.flush()
            db.add(OrganizationMember(organization_id=TEAM_ID, user_id=user.id, role=OrganizationRole.OWNER))
        # An organization's subscription has no user; only the personal one names it.
        for org_id, owner in ((personal.id, user.id), (TEAM_ID, None)):
            sub = (await db.execute(select(Subscription).where(Subscription.organization_id == org_id))).scalar_one_or_none()
            if sub is None:
                db.add(Subscription(user_id=owner, organization_id=org_id, status="active", mandate_verified=True))
            else:
                sub.status, sub.mandate_verified = "active", True
        cluster = (await db.execute(select(Cluster).where(Cluster.name == CLUSTER_NAME))).scalar_one_or_none()
        if cluster is None:
            now = datetime.now(timezone.utc).replace(tzinfo=None)
            cluster = Cluster(user_id=user.id, organization_id=TEAM_ID, name=CLUSTER_NAME, provider="hetzner",
                              region="nbg1", tier="dedicated", status="running", kubernetes_version="v1.34.2+rke2r1",
                              provisioning_started_at=now, provisioning_completed_at=now)
            db.add(cluster)
        raw = generate_api_key()
        db.add(APIKey(user_id=user.id, key_hash=hash_api_key(raw), key_prefix=generate_key_prefix(raw), name="tfacc"))
        await db.commit()
        print(json.dumps({
            "api_key": raw, "organization_id": str(TEAM_ID), "organization_slug": TEAM_SLUG,
            "personal_organization_id": str(personal.id), "cluster_id": str(cluster.id), "cluster_name": CLUSTER_NAME,
        }))


asyncio.run(main())
