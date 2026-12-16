from __future__ import annotations

import json
import re
from json import JSONDecodeError
from typing import Any, Iterator, Mapping, Optional, Union
from urllib import parse, request
from urllib.error import HTTPError, URLError
from uuid import uuid4

from ._operations import OPERATIONS

AccountType = str
DEFAULT_MAX_RESPONSE_BYTES = 10 << 20
DEFAULT_MAX_MULTIPART_BYTES = 20 << 20
_REMOVE_HEADER = object()


class PatchClientError(Exception):
    def __init__(
        self,
        status_code: int,
        payload: Any,
        *,
        method: Optional[str] = None,
        url: Optional[str] = None,
    ):
        self.status_code = status_code
        self.payload = payload
        self.method = method
        self.url = url
        context = ""
        if method and url:
            context = f" ({method} {url})"
        super().__init__(f"PATCH API request failed with status {status_code}{context}")


class PatchClientV3:
    def __init__(
        self,
        base_url: str = "https://patch-api.conalog.com",
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        timeout: float = 30.0,
        default_headers: Optional[Mapping[str, str]] = None,
        max_response_bytes: int = DEFAULT_MAX_RESPONSE_BYTES,
        allow_insecure_http: bool = False,
        follow_redirects: bool = True,
    ):
        parsed = parse.urlsplit(base_url)
        if parsed.scheme not in {"http", "https"}:
            raise ValueError("base_url must use http:// or https://")
        if not parsed.hostname:
            raise ValueError("base_url must include a hostname")
        if parsed.username or parsed.password:
            raise ValueError("base_url must not include credentials")
        if parsed.query or parsed.fragment:
            raise ValueError("base_url must not include query or fragment")
        try:
            _ = parsed.port
        except ValueError as err:
            raise ValueError("base_url must include a valid port") from err
        if parsed.scheme != "https" and not allow_insecure_http:
            raise ValueError("insecure http base_url requires allow_insecure_http=True")

        self.base_url = base_url.rstrip("/")
        self.access_token = access_token
        self.account_type = account_type
        self.timeout = timeout
        self.allow_insecure_http = allow_insecure_http
        self.default_headers = dict(default_headers or {})
        self.max_response_bytes = (
            max_response_bytes if max_response_bytes > 0 else DEFAULT_MAX_RESPONSE_BYTES
        )
        if follow_redirects:
            self._opener = request.build_opener(_SafeRedirectHandler())
        else:
            self._opener = request.build_opener(_NoRedirectHandler())
        self._no_redirect_opener = request.build_opener(_NoRedirectHandler())

    def set_access_token(self, token: Optional[str]) -> None:
        self.access_token = token

    def set_account_type(self, account_type: Optional[AccountType]) -> None:
        self.account_type = account_type

    def authenticate_user(self, payload: Mapping[str, Any]) -> Any:
        return self._request(
            "POST",
            "/api/v3/account/auth-with-password",
            json_body=payload,
            suppress_credentials=True,
        )

    def list_oauth_methods(
        self,
        provider: Optional[str] = None,
        redirect_url: Optional[str] = None,
    ) -> Any:
        return self._request(
            "GET",
            "/api/v3/account/auth-methods",
            query={"provider": provider, "redirect_url": redirect_url},
            suppress_credentials=True,
        )

    def start_oauth_login(
        self,
        provider: str,
        redirect_url: Optional[str] = None,
    ) -> Any:
        try:
            return self._request(
                "GET",
                "/api/v3/account/login-with-oauth2",
                query={"provider": provider, "redirect_url": redirect_url},
                suppress_credentials=True,
            )
        except PatchClientError as err:
            if err.status_code == 302 and isinstance(err.payload, dict):
                location = err.payload.get("Location")
                if isinstance(location, str):
                    return location
            raise

    def refresh_user_token(
        self,
        payload: Optional[Mapping[str, Any]] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        merged_headers = self._merge_headers(headers, access_token, account_type)
        effective_headers = _merge_final_headers(self.default_headers, merged_headers)
        if not _has_non_empty_header(effective_headers, "Account-Type"):
            raise ValueError("refresh_user_token requires Account-Type")
        return self._request(
            "POST",
            "/api/v3/account/refresh-token",
            json_body=payload,
            headers=merged_headers,
        )

    def get_account_info(
        self,
        device_access: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        if device_access is not None and device_access not in {"write", "unlink"}:
            raise ValueError("device_access must be 'write' or 'unlink'")
        return self._request(
            "GET",
            "/api/v3/account/",
            query={"device_access": device_access},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_combiner_model_info(
        self,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            "/api/v3/model-info/combiners",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_inverter_model_info(
        self,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            "/api/v3/model-info/inverters",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_module_model_info(
        self,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            "/api/v3/model-info/modules",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def create_org_member(
        self,
        organization_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            f"/api/v3/orgs/{_encode_path(organization_id)}/members",
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def create_organization_member(
        self,
        organization_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self.create_org_member(
            organization_id,
            payload,
            access_token=access_token,
            account_type=account_type,
            headers=headers,
        )

    def assign_plant_permission(
        self,
        organization_id: str,
        plant_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            (
                f"/api/v3/orgs/{_encode_path(organization_id)}/plants/"
                f"{_encode_path(plant_id)}/permissions/grant"
            ),
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def remove_plant_permission(
        self,
        organization_id: str,
        plant_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            (
                f"/api/v3/orgs/{_encode_path(organization_id)}/plants/"
                f"{_encode_path(plant_id)}/permissions/revoke"
            ),
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_list(
        self,
        page: Optional[int] = None,
        size: Optional[int] = None,
        full: Optional[bool] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            "/api/v3/plants",
            query={"page": page, "size": size, "full": full},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def create_plant(
        self,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            "/api/v3/plants",
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_details(
        self,
        plant_id: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_blueprint(
        self,
        plant_id: str,
        date: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/blueprint",
            query={"date": date},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_plant_blueprints(
        self,
        plant_id: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/blueprints",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def record_plant_blueprint(
        self,
        plant_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            f"/api/v3/plants/{_encode_path(plant_id)}/blueprints/record",
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_blueprint_data(
        self,
        plant_id: str,
        blueprint_id: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            (
                f"/api/v3/plants/{_encode_path(plant_id)}/blueprints/"
                f"{_encode_path(blueprint_id)}"
            ),
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_plant_comments(
        self,
        plant_id: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/comments",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def start_plant_comment_thread(
        self,
        plant_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            f"/api/v3/plants/{_encode_path(plant_id)}/comments/start_thread",
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def edit_plant_comment(
        self,
        plant_id: str,
        comment_id: str,
        payload: Optional[Mapping[str, Any]] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            (
                f"/api/v3/plants/{_encode_path(plant_id)}/comments/"
                f"{_encode_path(comment_id)}/edit"
            ),
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def reply_plant_comment(
        self,
        plant_id: str,
        comment_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            (
                f"/api/v3/plants/{_encode_path(plant_id)}/comments/"
                f"{_encode_path(comment_id)}/reply"
            ),
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def change_plant_comment_state(
        self,
        plant_id: str,
        comment_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            (
                f"/api/v3/plants/{_encode_path(plant_id)}/comments/"
                f"{_encode_path(comment_id)}/state"
            ),
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_plant_filters(
        self,
        plant_id: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/filters",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def create_plant_filter(
        self,
        plant_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            f"/api/v3/plants/{_encode_path(plant_id)}/filters/create",
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def delete_plant_filter(
        self,
        plant_id: str,
        filter_id: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "DELETE",
            f"/api/v3/plants/{_encode_path(plant_id)}/filters/{_encode_path(filter_id)}",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def rename_plant_filter(
        self,
        plant_id: str,
        filter_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            (
                f"/api/v3/plants/{_encode_path(plant_id)}/filters/"
                f"{_encode_path(filter_id)}/rename"
            ),
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_anomaly_timeline(
        self,
        plant_id: str,
        date: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/indicator/anomaly",
            query={"date": date},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_anomaly_logs(
        self,
        plant_id: str,
        date: str,
        map_id: Optional[str] = None,
        map_type: Optional[str] = None,
        type: Optional[str] = None,
        severity: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/indicator/anomaly/logs",
            query={
                "date": date,
                "map_id": map_id,
                "map_type": map_type,
                "type": type,
                "severity": severity,
            },
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def filter_plant_anomaly_logs(
        self,
        plant_id: str,
        date: str,
        map_id: Optional[str] = None,
        map_type: Optional[str] = None,
        type: Optional[str] = None,
        severity: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/indicator/anomaly/logs/filter",
            query={
                "date": date,
                "map_id": map_id,
                "map_type": map_type,
                "type": type,
                "severity": severity,
            },
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_anomaly_snapshots(
        self,
        plant_id: str,
        date: str,
        map_id: Optional[str] = None,
        map_type: Optional[str] = None,
        type: Optional[str] = None,
        severity: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/indicator/anomaly/snapshots",
            query={
                "date": date,
                "map_id": map_id,
                "map_type": map_type,
                "type": type,
                "severity": severity,
            },
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_device_state(
        self,
        plant_id: str,
        date: str,
        fields: Optional[list[str]] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/indicator/device-state",
            query={"date": date, "fields": ",".join(fields) if fields else None},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_asset_health_level(
        self,
        plant_id: str,
        unit: str,
        date: str,
        view: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/indicator/health-level/{_encode_path(unit)}",
            query={"date": date, "view": view},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_inverter_logs(
        self,
        plant_id: str,
        page: Optional[int] = None,
        size: Optional[int] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/logs/inverter",
            query={"page": page, "size": size},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def list_inverter_logs_by_id(
        self,
        plant_id: str,
        inverter_id: str,
        page: Optional[int] = None,
        size: Optional[int] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/logs/inverters/{_encode_path(inverter_id)}",
            query={"page": page, "size": size},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_latest_device_metrics(
        self,
        plant_id: str,
        include_state: Optional[bool] = None,
        ago: Optional[int] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/metrics/device/latest",
            query={"includeState": include_state, "ago": ago},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_latest_inverter_metrics(
        self,
        plant_id: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/metrics/inverter/latest",
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_metrics_by_date(
        self,
        plant_id: str,
        source: str,
        unit: str,
        interval: str,
        date: str,
        before: Optional[int] = None,
        fields: Optional[list[str]] = None,
        ids: Optional[list[str]] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            (
                f"/api/v3/plants/{_encode_path(plant_id)}/metrics/"
                f"{_encode_path(source)}/{_encode_path(unit)}-{_encode_path(interval)}"
            ),
            query={
                "date": date,
                "before": before,
                "fields": ",".join(fields) if fields else None,
                "id": ids,
            },
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_registry_timeline(
        self,
        plant_id: str,
        date: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/registry",
            query={"date": date},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_registry_logs(
        self,
        plant_id: str,
        date: str,
        asset_id: Optional[str] = None,
        map_id: Optional[str] = None,
        asset_type: Optional[str] = None,
        map_type: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/registry/logs",
            query={
                "date": date,
                "asset_id": asset_id,
                "map_id": map_id,
                "asset_type": asset_type,
                "map_type": map_type,
            },
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def filter_plant_registry_logs(
        self,
        plant_id: str,
        date: Optional[str] = None,
        asset_id: Optional[str] = None,
        map_id: Optional[str] = None,
        asset_type: Optional[str] = None,
        map_type: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/registry/logs/filter",
            query={
                "date": date,
                "asset_id": asset_id,
                "map_id": map_id,
                "asset_type": asset_type,
                "map_type": map_type,
            },
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def register_asset_to_plant(
        self,
        plant_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            f"/api/v3/plants/{_encode_path(plant_id)}/registry/register",
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_registry_snapshots(
        self,
        plant_id: str,
        date: str,
        asset_id: Optional[str] = None,
        map_id: Optional[str] = None,
        asset_type: Optional[str] = None,
        map_type: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/registry/snapshots",
            query={
                "date": date,
                "asset_id": asset_id,
                "map_id": map_id,
                "asset_type": asset_type,
                "map_type": map_type,
            },
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_registry_stat(
        self,
        plant_id: str,
        date: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/registry/stat",
            query={"date": date},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def unregister_asset_from_plant(
        self,
        plant_id: str,
        payload: Mapping[str, Any],
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "POST",
            f"/api/v3/plants/{_encode_path(plant_id)}/registry/unregister",
            json_body=payload,
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_weather_forecast(
        self,
        plant_id: str,
        days: Optional[int] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/weather/forecast",
            query={"days": days},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def get_plant_weather_observed(
        self,
        plant_id: str,
        date: str,
        before: Optional[int] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._request(
            "GET",
            f"/api/v3/plants/{_encode_path(plant_id)}/weather/observed",
            query={"date": date, "before": before},
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def fieldwork_events(
        self,
        watch: Optional[str] = None,
        work_id: Optional[str] = None,
        surface: Optional[str] = None,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> "PatchEventStream":
        if watch == "unread" and (work_id is not None or surface is not None):
            raise ValueError("watch='unread' cannot be combined with work_id or surface")
        merged_headers = self._merge_headers(headers, access_token, account_type)
        effective_headers = _merge_final_headers(self.default_headers, merged_headers)
        if not _has_non_empty_header(effective_headers, "Authorization"):
            raise ValueError("fieldwork_events requires Authorization")
        return self._stream(
            "/api/v3/fieldwork/events",
            query={"watch": watch, "work_id": work_id, "surface": surface},
            headers=merged_headers,
        )

    def fieldwork_attachment_download(
        self,
        work_id: str,
        object_key: str,
        expires: str,
        signature: str,
        thumb: Optional[str] = None,
        *,
        headers: Optional[Mapping[str, str]] = None,
    ) -> bytes:
        query = {
            "work_id": work_id,
            "object_key": object_key,
            "expires": expires,
            "signature": signature,
            "thumb": thumb,
        }
        return self._request(
            "GET",
            "/api/v3/fieldwork/attachments/download",
            query=query,
            headers=_without_credentials(headers),
            raw_response=True,
            no_redirect=True,
            suppress_credentials=True,
        )

    def fieldwork_attachment_content(
        self,
        work_id: str,
        object_key: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> bytes:
        return self._request(
            "GET",
            "/api/v3/fieldwork/attachments/content",
            query={"work_id": work_id, "object_key": object_key},
            headers=self._merge_headers(headers, access_token, account_type),
            raw_response=True,
        )

    def upload_plant_files(
        self, plant_id: str, file: Any, name: Optional[str] = None, *,
        access_token: Optional[str] = None, account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._upload_plant_media("files", plant_id, file, name, access_token, account_type, headers)

    def upload_plant_images(
        self, plant_id: str, file: Any, name: Optional[str] = None, *,
        access_token: Optional[str] = None, account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        return self._upload_plant_media("images", plant_id, file, name, access_token, account_type, headers)

    def _upload_plant_media(
        self, kind: str, plant_id: str, file: Any, name: Optional[str],
        access_token: Optional[str], account_type: Optional[AccountType],
        headers: Optional[Mapping[str, str]],
    ) -> Any:
        return self._request(
            "POST", f"/api/v3/plants/{_encode_path(plant_id)}/{kind}",
            multipart=({"name": name} if name is not None else {}, {"filename": file}),
            headers=self._merge_headers(headers, access_token, account_type),
        )

    def call_operation(self, operation_id: str, **values: Any) -> Any:
        spec = OPERATIONS[operation_id]
        payload = values.pop("payload", None)
        headers = self._merge_headers(
            values.pop("headers", None), values.pop("access_token", None), values.pop("account_type", None)
        )
        if not spec["security"]:
            headers = _without_credentials(headers)
        effective_headers = _merge_final_headers(self.default_headers, headers)
        if spec["security"] and not _has_non_empty_header(effective_headers, "Authorization"):
            raise ValueError(f"{operation_id} requires Authorization")
        path = spec["path"]
        query: dict[str, Any] = {}
        for parameter in spec["params"]:
            name, location = parameter["name"], parameter["in"]
            key = name.lower().replace("-", "_")
            value = values.pop(key, None)
            if location == "path":
                if value is None:
                    raise ValueError(f"{operation_id} requires {key}")
                path = path.replace("{" + name + "}", _encode_path(str(value)))
            elif location == "query":
                if value is None and parameter["required"]:
                    raise ValueError(f"{operation_id} requires {key}")
                if value is not None:
                    query[name] = ",".join(map(_serialize_query_value, value)) if isinstance(value, (list, tuple)) and not parameter["explode"] else value
            elif location == "header" and value is not None:
                headers[name] = str(value)
            effective_headers = _merge_final_headers(self.default_headers, headers)
            if parameter["required"] and location == "header" and not _has_non_empty_header(effective_headers, name):
                raise ValueError(f"{operation_id} requires {name}")
            if name == "Idempotency-Key" and _has_non_empty_header(effective_headers, name):
                if not re.fullmatch(r"[A-Za-z0-9._:-]{8,128}", _header_value(effective_headers, name)):
                    raise ValueError("Idempotency-Key must use 8-128 safe characters")
                _set_header(headers, name, _header_value(effective_headers, name))
        if values:
            raise TypeError(f"unexpected arguments: {', '.join(sorted(values))}")
        content = spec["content"]
        if content == "multipart/form-data":
            raise TypeError(f"{operation_id} has a dedicated multipart method")
        if content not in {None, "application/json"}:
            raise TypeError(f"{operation_id} has a dedicated body method")
        if content == "application/json" and payload is None and spec.get("body_required"):
            raise ValueError(f"{operation_id} requires payload")
        return self._request(
            spec["method"], path, query=query, json_body=payload, headers=headers,
            suppress_credentials=not spec["security"],
            no_redirect=not spec["security"],
            raw_response=operation_id in {"fieldwork_attachment_content", "fieldwork_attachment_download"},
        )

    def _stream(
        self, path: str, *, query: Mapping[str, Any], headers: Mapping[str, str]
    ) -> "PatchEventStream":
        url = self._url(path, query)
        merged_headers = _merge_final_headers(
            self.default_headers, headers, {"Accept": "text/event-stream"}
        )
        _validate_headers(merged_headers)
        try:
            response = self._opener.open(request.Request(url, headers=merged_headers), timeout=self.timeout)
        except HTTPError as err:
            try:
                payload = _decode_response(self._read_limited(err), err.headers.get("Content-Type", ""))
            finally:
                err.close()
            raise PatchClientError(err.code, payload, method="GET", url=url) from err
        except URLError as err:
            raise PatchClientError(0, {"error": str(err.reason)}, method="GET", url=url) from err
        status_code = _response_status_code(response)
        content_type = response.headers.get("Content-Type", "")
        if status_code is None or not 200 <= status_code < 300:
            response.close()
            raise PatchClientError(status_code or 0, {"error": "SSE request failed"}, method="GET", url=url)
        if content_type.split(";", 1)[0].strip().lower() != "text/event-stream":
            response.close()
            raise PatchClientError(status_code, {"error": "expected text/event-stream"}, method="GET", url=url)
        return PatchEventStream(response)

    def _request(
        self,
        method: str,
        path: str,
        *,
        query: Optional[Mapping[str, Any]] = None,
        json_body: Optional[Any] = None,
        multipart: Optional[tuple[Mapping[str, Any], Mapping[str, Any]]] = None,
        headers: Optional[Mapping[str, str]] = None,
        raw_response: bool = False,
        no_redirect: bool = False,
        suppress_credentials: bool = False,
        raw_body: Optional[bytes] = None,
        body_content_type: Optional[str] = None,
        accepted_status_codes: Optional[set[int]] = None,
        return_metadata: bool = False,
    ) -> Any:
        url = self._url(path, query)

        merged_headers = _merge_final_headers(
            {"Accept": "application/json"}, self.default_headers, headers or {}
        )
        if suppress_credentials:
            merged_headers = _without_credentials(merged_headers)
        body: Optional[bytes] = None

        if json_body is not None:
            merged_headers = _without_headers(merged_headers, {"content-length", "content-type"})
            merged_headers["Content-Type"] = "application/json"
            body = json.dumps(json_body).encode("utf-8")
        elif multipart is not None:
            merged_headers = _without_headers(merged_headers, {"content-length", "content-type"})
            body, content_type = _encode_multipart(
                *multipart, max_bytes=DEFAULT_MAX_MULTIPART_BYTES
            )
            merged_headers["Content-Type"] = content_type
        elif raw_body is not None:
            merged_headers = _without_headers(merged_headers, {"content-length"})
            body = raw_body
            if body_content_type:
                merged_headers["Content-Type"] = body_content_type
        _validate_headers(merged_headers)

        req = request.Request(url=url, method=method, headers=merged_headers, data=body)

        try:
            opener = self._no_redirect_opener if no_redirect else self._opener
            with opener.open(req, timeout=self.timeout) as resp:
                try:
                    payload = self._read_limited(resp)
                except OverflowError as err:
                    raise PatchClientError(
                        0,
                        {"error": str(err)},
                        method=method,
                        url=url,
                    ) from err
                content_type = resp.headers.get("Content-Type", "")
                decoded = payload if raw_response else _decode_response(payload, content_type)
                status_code = _response_status_code(resp)
                if status_code is not None and (status_code < 200 or status_code >= 300):
                    raise PatchClientError(status_code, decoded, method=method, url=url)
                if return_metadata:
                    return decoded, status_code or 200, dict(resp.headers.items())
                return decoded
        except HTTPError as err:
            payload: Any
            if accepted_status_codes and err.code in accepted_status_codes:
                try:
                    payload_bytes = self._read_limited(err)
                    response_content_type = err.headers.get("Content-Type", "") if err.headers else ""
                    payload = _decode_response(payload_bytes, response_content_type)
                    response_headers = dict(err.headers.items()) if err.headers else {}
                finally:
                    err.close()
                if return_metadata:
                    return payload, err.code, response_headers
                return payload
            location = err.headers.get("Location") if err.headers else None
            if err.code == 302 and location:
                payload = {"Location": location}
                err.close()
            else:
                try:
                    payload_bytes = self._read_limited(err)
                    content_type = err.headers.get("Content-Type", "") if err.headers else ""
                    payload = _decode_response(payload_bytes, content_type)
                except OverflowError as size_err:
                    payload = {"error": str(size_err)}
                except Exception as read_err:
                    payload = {"error": f"failed to read error response: {read_err}"}
                finally:
                    err.close()
            raise PatchClientError(err.code, payload, method=method, url=url) from err
        except URLError as err:
            raise PatchClientError(
                0,
                {"error": str(err.reason) if getattr(err, "reason", None) else str(err)},
                method=method,
                url=url,
            ) from err
        except PatchClientError:
            raise
        except Exception as err:
            raise PatchClientError(
                0,
                {"error": str(err)},
                method=method,
                url=url,
            ) from err

    def _url(self, path: str, query: Optional[Mapping[str, Any]] = None) -> str:
        url = f"{self.base_url}{path}"
        query_items: list[tuple[str, str]] = []
        for key, value in (query or {}).items():
            if value is None:
                continue
            if isinstance(value, (list, tuple)):
                query_items.extend((key, _serialize_query_value(item)) for item in value if item is not None)
            else:
                query_items.append((key, _serialize_query_value(value)))
        return f"{url}?{parse.urlencode(query_items, doseq=True)}" if query_items else url

    def _read_limited(self, response: Any) -> bytes:
        payload = response.read(self.max_response_bytes + 1)
        if len(payload) > self.max_response_bytes:
            raise OverflowError(f"response exceeded {self.max_response_bytes} bytes")
        return payload

    def _merge_headers(
        self,
        extra: Optional[Mapping[str, str]],
        access_token: Optional[str],
        account_type: Optional[AccountType],
    ) -> dict[str, str]:
        headers: dict[str, str] = dict(extra or {})

        resolved_token = access_token if access_token is not None else self.access_token
        resolved_account_type = account_type if account_type is not None else self.account_type

        if resolved_token:
            normalized_token = resolved_token.strip()
            if normalized_token:
                headers["Authorization"] = (
                    normalized_token
                    if normalized_token.lower().startswith("bearer ")
                    else f"Bearer {normalized_token}"
                )
        if account_type == "":
            headers["Account-Type"] = _REMOVE_HEADER
        elif resolved_account_type:
            headers["Account-Type"] = resolved_account_type

        return headers

    def fieldwork_attachment_content_head(
        self,
        work_id: str,
        object_key: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> dict[str, Any]:
        if not work_id or not object_key:
            raise ValueError("work_id and object_key are required")
        body, status, response_headers = self._request(
            "HEAD",
            "/api/v3/fieldwork/attachments/content",
            query={"work_id": work_id, "object_key": object_key},
            headers=self._merge_headers(headers, access_token, account_type),
            return_metadata=True,
            accepted_status_codes={200, 206, 416},
            no_redirect=True,
        )
        return _head_result(body, status, response_headers)

    def fieldwork_attachment_download_head(
        self,
        work_id: str,
        object_key: str,
        expires: str,
        signature: str,
        thumb: Optional[str] = None,
        *,
        headers: Optional[Mapping[str, str]] = None,
    ) -> dict[str, Any]:
        if not work_id or not object_key or not expires or not signature:
            raise ValueError("work_id, object_key, expires, and signature are required")
        query = {
            "work_id": work_id,
            "object_key": object_key,
            "expires": expires,
            "signature": signature,
            "thumb": thumb,
        }
        body, status, response_headers = self._request(
            "HEAD",
            "/api/v3/fieldwork/attachments/download",
            query=query,
            headers=_without_credentials(headers),
            return_metadata=True,
            accepted_status_codes={200, 206, 416},
            no_redirect=True,
            suppress_credentials=True,
        )
        return _head_result(body, status, response_headers)

    def file_upload(
        self,
        file: Any,
        command_key: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        merged_headers = self._merge_headers(headers, access_token, account_type)
        if not re.fullmatch(r"[A-Za-z0-9._:-]{8,128}", command_key):
            raise ValueError("Idempotency-Key must use 8-128 safe characters")
        merged_headers["Idempotency-Key"] = command_key
        return self._request(
            "POST",
            "/api/v3/files",
            multipart=({}, {"file": file}),
            headers=merged_headers,
            no_redirect=True,
        )

    def file_upload_bytes(
        self,
        session_id: str,
        upload_context: str,
        upload_offset: Union[int, str],
        data: bytes,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Any:
        if not session_id or not upload_context or upload_offset is None or upload_offset == "":
            raise ValueError("session_id, Upload-Context, and Upload-Offset are required")
        if len(upload_context) > 8192:
            raise ValueError("Upload-Context must be at most 8192 characters")
        try:
            parsed_offset = int(upload_offset)
        except (TypeError, ValueError) as err:
            raise ValueError("Upload-Offset must be a non-negative integer") from err
        if parsed_offset < 0:
            raise ValueError("Upload-Offset must be a non-negative integer")
        payload = bytes(data)
        if not 1 <= len(payload) <= 8 << 20:
            raise ValueError("upload byte chunk must contain 1 to 8388608 bytes")
        merged_headers = self._merge_headers(headers, access_token, account_type)
        merged_headers["Upload-Context"] = upload_context
        merged_headers["Upload-Offset"] = str(parsed_offset)
        return self._request(
            "PATCH",
            f"/api/v3/files/upload-sessions/{_encode_path(session_id)}/bytes",
            headers=merged_headers,
            raw_body=payload,
            body_content_type="application/offset+octet-stream",
            no_redirect=True,
        )

    def get_v4_plant_blueprint(
        self,
        plant_id: str,
        date: str,
        *,
        access_token: Optional[str] = None,
        account_type: Optional[AccountType] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> dict[str, Any]:
        if not date:
            raise ValueError("date is required")
        body, status, response_headers = self._request(
            "GET",
            f"/api/v4/plants/{_encode_path(plant_id)}/blueprint",
            query={"date": date},
            headers=self._merge_headers(headers, access_token, account_type),
            accepted_status_codes={304},
            return_metadata=True,
            no_redirect=True,
        )
        return {
            "status_code": status,
            "etag": _get_header(response_headers, "ETag"),
            "body": body,
        }

def _decode_response(payload: bytes, content_type: str) -> Any:
    if not payload:
        return None
    normalized_content_type = content_type.lower()
    if "json" in normalized_content_type:
        text = payload.decode("utf-8", errors="replace")
        try:
            return json.loads(text)
        except JSONDecodeError:
            return text
    if (
        normalized_content_type.startswith("text/")
        or "xml" in normalized_content_type
        or "html" in normalized_content_type
    ):
        return payload.decode("utf-8", errors="replace")
    return payload


def _encode_path(value: str) -> str:
    if value in {".", ".."}:
        raise ValueError("path values must not be '.' or '..'")
    return parse.quote(value, safe="")


def _serialize_query_value(value: Any) -> str:
    if isinstance(value, bool):
        return "true" if value else "false"
    return str(value)


def _validate_headers(headers: Mapping[str, str]) -> None:
    for name, value in headers.items():
        if "\r" in str(name) or "\n" in str(name) or "\r" in str(value) or "\n" in str(value):
            raise ValueError("headers must not contain CR or LF")


def _merge_final_headers(*sources: Mapping[str, Any]) -> dict[str, str]:
    merged: dict[str, tuple[str, str]] = {}
    for source in sources:
        for name, value in source.items():
            key = name.lower()
            if value is _REMOVE_HEADER:
                merged.pop(key, None)
            else:
                merged[key] = (name, str(value))
    return dict(merged.values())


def _set_header(headers: dict[str, Any], name: str, value: Any) -> None:
    for existing in [key for key in headers if key.lower() == name.lower()]:
        del headers[existing]
    headers[name] = value


def _get_header(headers: Mapping[str, Any], name: str) -> Optional[str]:
    for key, value in headers.items():
        if key.lower() == name.lower():
            return str(value)
    return None


def _head_result(body: Any, status: int, headers: Mapping[str, Any]) -> dict[str, Any]:
    return {
        "status_code": status,
        "content_length": _get_header(headers, "Content-Length"),
        "content_range": _get_header(headers, "Content-Range"),
        "accept_ranges": _get_header(headers, "Accept-Ranges"),
        "etag": _get_header(headers, "ETag"),
        "body": body,
    }


def _encode_multipart(
    fields: Mapping[str, Any],
    files: Mapping[str, Any],
    *,
    max_bytes: int = DEFAULT_MAX_MULTIPART_BYTES,
) -> tuple[bytes, str]:
    boundary = uuid4().hex
    chunks: list[bytes] = []

    # ponytail: 20 MiB in-memory multipart ceiling; stream files if uploads need to exceed it.
    def add(*parts: bytes) -> None:
        chunks.extend(parts)
        if sum(map(len, chunks)) > max_bytes:
            raise ValueError(f"multipart body exceeded {max_bytes} bytes")

    for name, value in fields.items():
        if value is None:
            continue
        disposition_name = _multipart_token(name)
        _validate_headers({"field": str(name), "value": str(value)})
        add(
            f"--{boundary}\r\n".encode(),
            f'Content-Disposition: form-data; name="{disposition_name}"\r\n\r\n'.encode(),
            str(value).encode(),
            b"\r\n",
        )
    for name, value in files.items():
        filename = getattr(value, "name", name)
        data = _read_multipart_file(value, max_bytes)
        if not isinstance(data, bytes):
            raise TypeError("multipart files must be bytes or binary file objects")
        disposition_name = _multipart_token(name)
        disposition_filename = _multipart_token(filename)
        add(
            f"--{boundary}\r\n".encode(),
            (
                f'Content-Disposition: form-data; name="{disposition_name}"; '
                f'filename="{disposition_filename}"\r\n'
            ).encode(),
            b"Content-Type: application/octet-stream\r\n\r\n",
            data,
            b"\r\n",
        )
    add(f"--{boundary}--\r\n".encode())
    return b"".join(chunks), f"multipart/form-data; boundary={boundary}"


def _read_multipart_file(value: Any, max_bytes: int) -> bytes:
    if isinstance(value, bytes):
        if len(value) > max_bytes:
            raise ValueError(f"multipart body exceeded {max_bytes} bytes")
        return value
    if not hasattr(value, "read"):
        raise TypeError("multipart files must be bytes or binary file objects")
    chunks = bytearray()
    size = 0
    while True:
        chunk = value.read(max_bytes - size + 1)
        if not isinstance(chunk, bytes):
            raise TypeError("multipart files must be bytes or binary file objects")
        if not chunk:
            return bytes(chunks)
        size += len(chunk)
        if size > max_bytes:
            raise ValueError(f"multipart body exceeded {max_bytes} bytes")
        chunks.extend(chunk)


def _multipart_token(value: Any) -> str:
    text = str(value)
    _validate_headers({"multipart value": text})
    return text.replace("\\", "\\\\").replace('"', '\\"')


def _without_credentials(headers: Optional[Mapping[str, str]]) -> dict[str, str]:
    return _without_headers(headers or {}, {"authorization", "account-type"})


def _without_headers(headers: Mapping[str, str], names: set[str]) -> dict[str, str]:
    return {
        name: value
        for name, value in headers.items()
        if name.lower() not in names
    }


class PatchEventStream:
    def __init__(self, response: Any):
        self._response = response

    def __enter__(self) -> "PatchEventStream":
        return self

    def __exit__(self, *_: Any) -> None:
        self.close()

    def __iter__(self) -> Iterator[bytes]:
        return iter(self._response)

    def close(self) -> None:
        self._response.close()


def _operation_method(operation_id: str) -> Any:
    def method(self: PatchClientV3, **kwargs: Any) -> Any:
        return self.call_operation(operation_id, **kwargs)
    method.__name__ = operation_id
    return method


for _operation_id in OPERATIONS:
    if not hasattr(PatchClientV3, _operation_id):
        setattr(PatchClientV3, _operation_id, _operation_method(_operation_id))


class _NoRedirectHandler(request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # type: ignore[override]
        return None


class _SafeRedirectHandler(request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # type: ignore[override]
        old_url = parse.urlsplit(req.full_url)
        new_url = parse.urlsplit(newurl)
        if new_url.scheme not in {"http", "https"}:
            return None
        # Never follow HTTPS->HTTP downgrades.
        is_downgrade = old_url.scheme == "https" and new_url.scheme != "https"
        if is_downgrade:
            return None
        # Never follow cross-origin redirects.
        same_host = (
            old_url.hostname == new_url.hostname
            and _normalized_port(old_url) == _normalized_port(new_url)
        )
        if not same_host:
            return None
        # Do not follow redirects for auth-bearing requests.
        if _has_non_empty_header(req.headers, "Authorization"):
            return None
        # For redirects that preserve method/body (307/308), do not replay body-bearing requests.
        if code in {307, 308} and req.data is not None:
            return None
        redirected = super().redirect_request(req, fp, code, msg, headers, newurl)
        if redirected is None:
            return None
        return redirected


def _has_non_empty_header(headers: Mapping[str, str], name: str) -> bool:
    lowered = name.lower()
    for key, value in headers.items():
        if key.lower() == lowered and bool(str(value).strip()):
            return True
    return False


def _header_value(headers: Mapping[str, str], name: str) -> str:
    lowered = name.lower()
    return next((str(value).strip() for key, value in headers.items() if key.lower() == lowered), "")


def _normalized_port(parts: parse.SplitResult) -> Optional[int]:
    if parts.port is not None:
        return parts.port
    if parts.scheme == "http":
        return 80
    if parts.scheme == "https":
        return 443
    return None


def _response_status_code(response: Any) -> Optional[int]:
    status = getattr(response, "status", None)
    if isinstance(status, int):
        return status
    getcode = getattr(response, "getcode", None)
    if callable(getcode):
        value = getcode()
        if isinstance(value, int):
            return value
    return None
