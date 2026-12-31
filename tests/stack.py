# тестовый шлюз вместо nginx + заглушка Telegram
import http.server as h, http.client, json, threading, urllib.parse
ROUTES=[('/oauth2/',8081),('/.well-known/oauth-authorization-server',8081),('/.well-known/oauth-protected-resource',8084),('/mcp',8084),('/',8083)]
class P(h.BaseHTTPRequestHandler):
    def log_message(s,*a): pass
    def go(s):
        port=next(p for x,p in ROUTES if s.path.startswith(x))
        n=int(s.headers.get('Content-Length') or 0); body=s.rfile.read(n) if n else None
        c=http.client.HTTPConnection('127.0.0.1',port); c.request(s.command,s.path,body,dict(s.headers)); r=c.getresponse(); d=r.read()
        s.send_response(r.status)
        for k,v in r.getheaders():
            if k.lower() not in('content-length','date','server','connection','transfer-encoding'): s.send_header(k,v)
        s.send_header('Content-Length',str(len(d))); s.end_headers(); s.wfile.write(d)
    do_GET=do_POST=do_PATCH=do_DELETE=go
queue=[]; sent=[]; uid=[0]
class T(h.BaseHTTPRequestHandler):
    def log_message(s,*a): pass
    def out(s,o):
        d=json.dumps(o).encode(); s.send_response(200); s.send_header('Content-Length',str(len(d))); s.end_headers(); s.wfile.write(d)
    def do_GET(s):
        if s.path.startswith('/sent'): return s.out(sent)
        if s.path.startswith('/push'):
            uid[0]+=1; t=urllib.parse.parse_qs(s.path.split('?')[1])['t'][0]
            queue.append({'update_id':uid[0],'message':{'chat':{'id':42,'type':'private'},'text':t}}); return s.out({})
        r=queue[:]; queue.clear(); s.out({'ok':True,'result':r})
    def do_POST(s):
        body=json.loads(s.rfile.read(int(s.headers['Content-Length'])))
        if 'text' in body: sent.append(body['text'])
        s.out({'ok':True})
threading.Thread(target=h.ThreadingHTTPServer(('127.0.0.1',9999),T).serve_forever,daemon=True).start()
h.ThreadingHTTPServer(('127.0.0.1',8080),P).serve_forever()
