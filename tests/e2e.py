import urllib.request as u, urllib.parse as q, json, time, re, hashlib, base64, http.cookiejar
B='http://localhost:8080'; ok=0
class NR(u.HTTPRedirectHandler):
    def redirect_request(*a): return None
def client(): return u.build_opener(u.HTTPCookieProcessor(http.cookiejar.CookieJar()),NR)
def req(o,url,method='GET',data=None,headers={}):
    if not url.startswith('http'): url=B+url
    try: r=o.open(u.Request(url,data,headers,method=method),timeout=20)
    except u.HTTPError as e: r=e
    return r.status if hasattr(r,'status') else r.code, r.headers, r.read().decode(errors='replace')
def check(name,cond,info=''):
    global ok
    print(('OK  ' if cond else 'FAIL'),name,'' if cond else info); ok+=not cond
def follow(o,url):
    for _ in range(10):
        s,h,b=req(o,url)
        if s!=302: return s,h,b,url
        url=q.urljoin(url if url.startswith('http') else B+url,h['Location'])
def devlogin(o,who,start='/login/start'):
    s,h,b,url=follow(o,start)
    lid=re.search(r'/oauth2/login/dev\?id=([\w-]+)',b).group(1)
    follow(o,B+'/oauth2/login/dev?id='+lid)
    return follow(o,f'{B}/oauth2/callback/dev?state={lid}&code={who}')
def confirm(o,url):
    page=follow(o,url)[2]; t=re.search(r'name="ticket" value="([\w-]+)"',page)
    return t and req(o,'/oauth2/device/approve','POST',q.urlencode({'ticket':t.group(1)}).encode(),{'Content-Type':'application/x-www-form-urlencoded'})
def api(o,path,method='GET',body=None,hdr=True):
    s,h,b=req(o,'/api/v1'+path,method,json.dumps(body).encode() if body is not None else None,{'Content-Type':'application/json',**({'X-Requested-With':'kanban'} if hdr else {})})
    return s,(json.loads(b) if b[:1] in '[{' else b)
a,bo=client(),client()
s,h,b=req(client(),'/'); check('гостю показан лендинг',s==200 and 'data-reveal' in b)
s,h,b=req(client(),'/config'); check('публичный конфиг',s==200 and 'bot' in b,(s,b))
s,h,b,url=devlogin(a,'alice'); check('вход Алисы (code+PKCE)',s==200 and 'class="frame"' in b,(s,url,b[:200]))
devlogin(bo,'boris')
url=devlogin(client(),'alice','/login/start?next=/miniapp')[3]; check('после входа возврат в мини-апп',url.endswith('/miniapp'),url)
url=devlogin(client(),'alice','/login/start?next=//evil.example')[3]; check('чужой next отброшен',url==B+'/',url)
_,me=api(a,'/users/me'); _,bm=api(bo,'/users/me'); check('профиль через token exchange',me['name']=='Алиса' and 'admin' in me['roles'],me)
check('без входа 401',api(client(),'/projects')[0]==401)
check('CSRF-защита',api(a,'/projects','POST',{'name':'x'},hdr=False)[0]==403)
s,p=api(a,'/projects','POST',{'name':'Курсовая'}); check('создание проекта',s==200,p); P='/projects/'+p['id']; col=[c['id'] for c in p['columns']]
s,p=api(a,P+'/cards','POST',{'column_id':col[0],'title':'Сделать API','labels':['go'],'due':'2027-01-15'}); card=p['cards'][0]['id']; check('создание карточки',s==200)
check('перемещение',api(a,P+'/cards/'+card,'PATCH',{'column_id':col[1],'position':0})[1]['cards'][0]['column_id']==col[1])
check('чужой проект скрыт',api(bo,P)[0]==404)
api(a,P+'/members','POST',{'user_id':bm['id'],'role':'viewer'})
check('наблюдатель читает',api(bo,P)[0]==200)
check('наблюдатель не пишет',api(bo,P+'/cards','POST',{'column_id':col[0],'title':'x'})[0]==403)
s,p=api(a,P+f'/cards/{card}/attachments','POST',{'name':'a.txt','data':base64.b64encode(b'hello').decode()}); fid=p['cards'][0]['files'][0]['id']
s,h,b=req(a,f'/api/v1{P}/files/{fid}'); check('вложение',b=='hello' and 'attachment' in h['Content-Disposition'])
check('комментарий',api(a,P+f'/cards/{card}/comments','POST',{'text':'Готово?'})[0]==200)
from concurrent.futures import ThreadPoolExecutor as E
with E(8) as ex: codes=list(ex.map(lambda i:api(a,P+'/cards','POST',{'column_id':col[0],'title':f't{i}'})[0],range(8)))
check('параллельные записи не теряются',len(api(a,P)[1]['cards'])==9 and set(codes)=={200},codes)
import subprocess
def sql(query):
    return subprocess.run(['psql','-h','127.0.0.1','-p','55432','-U','taskup','-d','postgres','-tAc',query],capture_output=True,text=True).stdout.strip()
check('миграции применены',sql('select count(*) from schema_migrations')=='4')
check('таблицы закрыты RLS от Data API',sql("select count(*) from pg_tables where schemaname='public' and not rowsecurity")=='0')
check('данные лежат в PostgreSQL',sql('select count(*) from cards')=='9' and sql("select encode(data,'escape') from attachments")=='hello')
evil="'); DROP TABLE cards; -- \u00e9 \U0001F600"
s,p=api(a,P+'/cards','POST',{'column_id':col[0],'title':evil,'labels':['a,b','x']}); made=[c for c in p['cards'] if c['title']==evil]
check('кавычки и эмодзи сохраняются как есть',made and made[0]['labels']==['a,b','x'])
api(a,P+'/cards/'+made[0]['id'],'DELETE')
check('исполнитель не из проекта отклонён',api(a,P+'/cards/'+card,'PATCH',{'assignees':['nobody']})[0]==400)
check('назначение исполнителя',api(a,P+'/cards/'+card,'PATCH',{'assignees':[me['id']]})[0]==200)
s,tmp=api(a,'/projects','POST',{'name':'временный'}); T='/projects/'+tmp['id']
s,tmp=api(a,T+'/cards','POST',{'column_id':tmp['columns'][0]['id'],'title':'x'})
check('удаление колонки с задачами',api(a,T+'/columns/'+tmp['columns'][0]['id'],'DELETE')[1]['cards']==[])
check('удаление проекта',api(a,T,'DELETE')[0]==200 and api(a,T)[0]==404 and sql('select count(*) from projects')=='1')
# вход по коду
w=client(); s,h,b=req(w,'/login/code','POST',b''); d=json.loads(b)
_,_,page,_=follow(a,d['url']); lid=re.search(r'login/dev\?id=([\w-]+)',page).group(1)
follow(a,B+'/oauth2/login/dev?id='+lid)
check('без подтверждения доступа нет',follow(a,f'{B}/oauth2/callback/dev?state={lid}&code=alice') and '"pending"' in req(w,'/login/code/poll','POST',b'')[2])
lid=re.search(r'login/dev\?id=([\w-]+)',follow(a,d['url'])[2])
check('одноразовый код ещё действует',lid); lid=lid.group(1)
follow(a,B+'/oauth2/login/dev?id='+lid); confirm(a,f'{B}/oauth2/callback/dev?state={lid}&code=alice')
check('вход по коду (device flow)','"ok"' in req(w,'/login/code/poll','POST',b'')[2])
# MCP
ver='v'*43; ch=base64.urlsafe_b64encode(hashlib.sha256(ver.encode()).digest()).decode().rstrip('=')
m=client(); red='http://127.0.0.1:33418/callback'
s,h,b=req(m,'/oauth2/authorize?'+q.urlencode(dict(client_id='mcp-client',redirect_uri=red,response_type='code',code_challenge=ch,code_challenge_method='S256',resource=B+'/mcp',scope='mcp:read:write',idp_hint='x')))
lid=re.search(r'login/dev\?id=([\w-]+)',b).group(1); follow(m,B+'/oauth2/login/dev?id='+lid)
s,h,b=req(m,f'/oauth2/callback/dev?state={lid}&code=alice')
t=re.search(r'name="ticket" value="([\w-]+)"',b); check('MCP-клиент спрашивает согласие',s==200 and t,(s,b[:200]))
s,h,b=req(m,'/oauth2/consent','POST',q.urlencode({'ticket':t.group(1)}).encode(),{'Content-Type':'application/x-www-form-urlencoded'})
code=q.parse_qs(q.urlparse(h['Location']).query)['code'][0]
form=dict(grant_type='authorization_code',client_id='mcp-client',code=code,redirect_uri=red,code_verifier=ver,resource=B+'/mcp')
FH={'Content-Type':'application/x-www-form-urlencoded'}
s,h,b=req(m,'/oauth2/token','POST',q.urlencode(form).encode(),FH); tok=json.loads(b); check('токен для MCP',s==200,b)
check('код одноразовый',req(m,'/oauth2/token','POST',q.urlencode(form).encode(),FH)[0]==400)
def rpc(method,params=None,t=None):
    return req(m,'/mcp','POST',json.dumps({'jsonrpc':'2.0','id':1,'method':method,'params':params or {}}).encode(),{'Authorization':'Bearer '+(t or tok['access_token'])})
check('MCP initialize',rpc('initialize')[0]==200)
check('MCP list_projects','Курсовая' in rpc('tools/call',{'name':'list_projects','arguments':{}})[2])
check('MCP-токен не принимается ядром напрямую',req(client(),'http://localhost:8082/projects',headers={'Authorization':'Bearer '+tok['access_token']})[0]==401)
check('MCP без токена 401',rpc('tools/list',t='bad')[0]==401)
r=dict(grant_type='refresh_token',client_id='mcp-client',refresh_token=tok['refresh_token'],resource=B+'/mcp')
check('refresh',req(m,'/oauth2/token','POST',q.urlencode(r).encode(),FH)[0]==200)
check('старый refresh отклонён',req(m,'/oauth2/token','POST',q.urlencode(r).encode(),FH)[0]==400)
# Telegram
def tg(text,expect,wait=15):
    n=len(json.loads(req(client(),'http://127.0.0.1:9999/sent')[2]))
    req(client(),'http://127.0.0.1:9999/push?'+q.urlencode({'t':text}))
    for _ in range(wait*5):
        new=json.loads(req(client(),'http://127.0.0.1:9999/sent')[2])[n:]
        if any(expect in x for x in new): return new[-1]
        time.sleep(.2)
    return ''
msg=tg('/login','user_code='); url=re.search(r'http\S+',msg).group(0) if msg else ''
_,_,page,_=follow(a,url); lid=re.search(r'login/dev\?id=([\w-]+)',page).group(1)
follow(a,B+'/oauth2/login/dev?id='+lid); confirm(a,f'{B}/oauth2/callback/dev?state={lid}&code=alice')
for _ in range(75):
    if 'Вход выполнен' in req(client(),'http://127.0.0.1:9999/sent')[2].encode().decode('unicode_escape'): break
    time.sleep(.2)
check('бот: проекты после входа','Курсовая' in tg('/projects','Курсовая'))
check('бот: доска','Сделать API' in tg('/board 1','Сделать API'))
check('бот: новая задача','из "телеграма"' in tg('/add 1 из "телеграма"','телеграма'))
mv=tg('/move 1 3','Готово')
board=api(a,P)[1]; last=board['columns'][2]['id']
check('бот: перемещение',any(c['column_id']==last for c in board['cards']),mv)
s,h,b=req(a,'/logout/all','POST',b''); check('выход везде',s==302 and api(a,'/projects')[0]==401)
print('ошибок:',ok)
