import hashlib
import io
import json
import unittest
import urllib.error

from registry_manifest import lookup, NoRedirect


class Response(io.BytesIO):
    def __init__(self, value, headers=None):
        super().__init__(value)
        self.headers=headers or {}


class RegistryManifest(unittest.TestCase):
    def test_digest(self):
        manifest=b'{"schemaVersion":2}'
        digest="sha256:"+hashlib.sha256(manifest).hexdigest()
        responses=iter([Response(b'{"token":"test"}'),Response(manifest,{"Docker-Content-Digest":digest})])
        self.assertEqual(lookup("0.1.0",opener=lambda *a,**kw:next(responses)),digest)

    def test_missing_and_denied(self):
        for status,code,allowed in ((404,"MANIFEST_UNKNOWN",True),(403,"DENIED",False),(404,"DENIED",False),(404,"NAME_UNKNOWN",False),(401,"UNAUTHORIZED",False)):
            calls=0
            def opener(request,**kw):
                nonlocal calls
                calls+=1
                if calls==1: return Response(b'{"token":"test"}')
                raise urllib.error.HTTPError(request.full_url,status,"failure",{},io.BytesIO(json.dumps({"errors":[{"code":code}]}).encode()))
            if allowed: self.assertIsNone(lookup("0.1.0","actor:token",True,opener=opener))
            else:
                with self.assertRaises(urllib.error.HTTPError): lookup("0.1.0","actor:token",True,opener=opener)


    def test_redirect_is_disabled(self):
        self.assertIsNone(NoRedirect().redirect_request(None,None,302,"redirect",{},"https://other.invalid"))

    def test_digest_mismatch_and_anonymous_missing(self):
        responses=iter([Response(b'{"token":"test"}'),Response(b"other",{"Docker-Content-Digest":"sha256:"+"a"*64})])
        with self.assertRaises(ValueError):
            lookup("0.1.0",opener=lambda *a,**kw:next(responses))
        def opener(request,**kw):
            if "/token?" in request.full_url: return Response(b'{"token":"test"}')
            raise urllib.error.HTTPError(request.full_url,404,"missing",{},io.BytesIO(b'{"errors":[{"code":"MANIFEST_UNKNOWN"}]}'))
        with self.assertRaises(urllib.error.HTTPError):
            lookup("0.1.0",allow_missing=True,opener=opener)
