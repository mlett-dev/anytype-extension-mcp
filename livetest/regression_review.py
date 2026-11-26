#!/usr/bin/env python3
"""Isolated regression review. Writes only to an explicitly selected test space.

All objects/schema created by this run are tracked and archived at the end.
No existing user object is changed. Prints observed checks, never credentials.
"""
import argparse,json,shlex,subprocess,time,uuid

class Client:
 def __init__(self,command):
  self.p=subprocess.Popen(shlex.split(command),stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True);self.seq=0
  self.rpc('initialize',{'protocolVersion':'2025-11-25','capabilities':{},'clientInfo':{'name':'regression-review','version':'1'}})
 def rpc(self,method,params):
  self.seq+=1;self.p.stdin.write(json.dumps({'jsonrpc':'2.0','id':self.seq,'method':method,'params':params})+'\n');self.p.stdin.flush();line=self.p.stdout.readline()
  if not line:raise RuntimeError('MCP process closed')
  return json.loads(line)['result']
 def call(self,tool,**args):
  r=self.rpc('tools/call',{'name':tool,'arguments':args});d=r.get('structuredContent') or json.loads(r['content'][0]['text'])
  if r.get('isError'):raise RuntimeError(d)
  return d
 def close(self):self.p.stdin.close();self.p.wait(timeout=15)

def run():
 parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('--command',required=True);parser.add_argument('--space',required=True);parser.add_argument('--fixture-file');parser.add_argument('--keep-fixture',action='store_true');parser.add_argument('--require-pass',action='store_true');args=parser.parse_args()
 c=Client(args.command);s=args.space;space=c.call('get-space',space_id=s)['space']
 if not space['name'].startswith('MCP Regression Tests'):raise SystemExit('Refusing writes outside the dedicated regression space')
 tracked=[];checks=[];prefix='LIVETEST review '+uuid.uuid4().hex[:8]
 def check(label,passed,**observed):checks.append(dict(check=label,passed=bool(passed),**observed))
 def track(r,key='object_id'):tracked.append(r[key]);return r[key]
 def prop(name,fmt):
  p=c.call('create-property',space_id=s,name=prefix+' '+name,format=fmt)['property'];tracked.append(p['id']);return p
 def typ(name,properties):
  t=c.call('create-type',space_id=s,name=prefix+' '+name,plural_name=prefix+' '+name+'s',layout='basic',icon={'format':'emoji','emoji':'🧩'},properties=[{'key':p['key']} for p in properties])['type'];tracked.append(t['id']);return t
 def create(t,name,**kw):
  r=c.call('create-objects-compact-many',space_id=s,items=[dict(type_key=t['key'],name=prefix+' '+name,**kw)])['objects'][0]
  if r.get('object_id'):tracked.append(r['object_id'])
  if r.get('error') and not r.get('created'):raise RuntimeError(r)
  if r.get('error'):check('create_reports_actual_success',False,error=r['error'],verification=r.get('quality',{}).get('verification'))
  return r['object_id']
 def read(oid):return c.call('get-object-compact',space_id=s,object_id=oid,include_properties=True,include_icon=True,include_type=True,max_properties=100,max_string_length=0,fields=['id','name','markdown','archived'])['object']
 try:
  x=prop('marker','text');person_link=prop('owner','objects');a=typ('alpha',[x,person_link]);b=typ('beta',[person_link])
  original=create(a,'template source',icon={'format':'emoji','emoji':'📘'},body='## Preserved body\n\nBody text.',properties=[{'key':x['key'],'text':'template default'}])
  template=c.call('template-create',space_id=s,object_id=original,name=prefix+' template');tid=track(template,'template_id')
  # Anytype deliberately blanks visible values in TemplateCreateFromObject.
  c.call('update-object-compact',space_id=s,object_id=tid,properties=[{'key':x['key'],'text':'template default'},{'key':person_link['key'],'objects':[original]}])
  for attempt in range(20):
   if any(t['id']==tid for t in c.call('list-templates',space_id=s,type_id=a['id'])['templates']):break
   time.sleep(.25)
  else:raise RuntimeError('new template never appeared in REST type templates')
  auto=create(a,'automatic entry');auto_read=read(auto)
  check('automatic_template_and_default',auto_read.get('properties',{}).get(x['key'],{}).get('value')=='template default',icon=auto_read.get('icon'))
  replacement=create(a,'replacement reference')
  exact=create(a,'explicit reference replacement',properties=[{'key':person_link['key'],'objects':[replacement]}])
  check('explicit_reference_replaces_template_default',read(exact).get('properties',{}).get(person_link['key'],{}).get('value')==[replacement])
  empty=create(a,'explicit reference clear',properties=[{'key':person_link['key'],'objects':[]}])
  check('explicit_reference_clear_survives_template',not read(empty).get('properties',{}).get(person_link['key'],{}).get('value'))
  duplicate_blocked=False
  try:create(a,'automatic entry')
  except RuntimeError:duplicate_blocked=True
  check('existing_object_blocks_duplicate_creation',duplicate_blocked)
  item=create(a,'entry',template_id=tid);initial=read(item)
  override=create(a,'explicit icon override',template_id=tid,icon={'format':'emoji','emoji':'🎯'})
  check('explicit_icon_overrides_same_format_template_icon',read(override).get('icon',{}).get('emoji')=='🎯',icon=read(override).get('icon'))
  c.call('update-object-compact',space_id=s,object_id=item,properties=[{'key':x['key'],'text':''}]);c.call('update-object-compact',space_id=s,object_id=item,name=prefix+' renamed')
  after=read(item);value=after.get('properties',{}).get(x['key'],{}).get('value');check('rename_preserves_explicitly_cleared_property',value in ('',None),actual=value)
  check('rename_preserves_icon_and_body',after.get('icon')==initial.get('icon') and after.get('markdown')==initial.get('markdown'))
  c.call('update-object-compact',space_id=s,object_id=item,icon={'format':'emoji','emoji':'🎯'});after=read(item);check('emoji_value_is_verified',after.get('icon',{}).get('emoji')=='🎯',icon=after.get('icon'))
  tools={t['name'] for t in c.rpc('tools/list',{})['tools']}
  if 'property-set-object-types' in tools:
   before_constraint=c.call('property-get-object-types',space_id=s,property_id=person_link['id'])['restrictions']
   preview=c.call('property-set-object-types',space_id=s,property_id=person_link['id'],allowed_type_ids=[a['id']])
   unchanged=c.call('property-get-object-types',space_id=s,property_id=person_link['id'])['restrictions']
   check('restriction_preview_is_read_only',preview['dry_run'] and unchanged==before_constraint)
   applied=c.call('property-set-object-types',space_id=s,property_id=person_link['id'],allowed_type_ids=[a['id']],apply=True)
   check('restriction_write_persists',applied.get('verified') and applied['restrictions']['allowed_type_ids']==[a['id']],result=applied)
   c.call('update-object-compact',space_id=s,object_id=item,properties=[{'key':person_link['key'],'objects':[original]}])
   wrong=create(b,'wrong owner type')
   refused=False
   try:c.call('update-object-compact',space_id=s,object_id=item,properties=[{'key':person_link['key'],'objects':[wrong]}])
   except RuntimeError:refused=True
   links=read(item).get('properties',{}).get(person_link['key'],{}).get('value') or []
   check('qm_enforces_native_restriction_without_losing_old_link',refused and links==[original])
   c.call('property-set-object-types',space_id=s,property_id=person_link['id'],allowed_type_ids=[],apply=True)
   cleared=c.call('property-get-object-types',space_id=s,property_id=person_link['id'])['restrictions']
   check('restriction_clear_is_explicit_and_verified',cleared['unrestricted'])
  q=c.call('query-create',space_id=s,name=prefix+' query',source=[a['id']],icon_emoji='📋');qid=track(q);qi=c.call('query-inspect',space_id=s,object_id=qid);vid=qi['views'][0]['id']
  c.call('query-view-update',space_id=s,object_id=qid,view_id=vid,name='Keep view',hide_icon=False,relations=[{'property_key':'name','visible':True,'width':333},{'property_key':x['key'],'visible':True,'width':222}])
  hidden=c.call('query-view-create',space_id=s,object_id=qid,name='Hidden probe',layout='table')
  hidden_id=hidden['view_id']
  c.call('query-view-update',space_id=s,object_id=qid,view_id=hidden_id,relations=[{'property_key':'name','visible':True,'width':301},{'property_key':x['key'],'visible':False,'width':170}])
  hidden_read=c.call('query-inspect',space_id=s,object_id=qid)
  hidden_view=next(v for v in hidden_read['views'] if v['id']==hidden_id)
  hidden_column=next(r for r in hidden_view['relations'] if r.get('api_property_key',r['property_key'])==x['key'])
  check('explicit_hidden_column_remains_hidden',not hidden_column['visible'],column=hidden_column)
  before=c.call('query-inspect',space_id=s,object_id=qid)
  result=c.call('query-set-source',space_id=s,object_id=qid,source=[b['id']]);time.sleep(.5)
  fresh=c.call('query-inspect',space_id=s,object_id=qid)
  check('query_source_readback_matches_success',fresh['source']==[b['id']],reported=result.get('source'),actual=fresh['source'])
  before_cols=[(r.get('api_property_key',r['property_key']),r['visible'],r.get('width',0)) for r in before['views'][0]['relations']]
  after_cols=[(r.get('api_property_key',r['property_key']),r['visible'],r.get('width',0)) for r in fresh['views'][0]['relations']]
  check('source_change_preserves_columns_widths_visibility',all(r in after_cols for r in before_cols),before=before_cols,after=after_cols)
  page=create(b,'embedded host');embed=c.call('block-embed-query',space_id=s,object_id=page,query_object_id=qid);block_id=embed['block_id']
  c.call('query-view-update',space_id=s,object_id=qid,view_id=vid,name='New source presentation')
  embedded=c.call('query-inspect',space_id=s,object_id=page,block_id=block_id)
  check('embed_has_independent_presentation',embedded['views'][0]['name']=='Keep view',source_view='New source presentation',embedded_view=embedded['views'][0]['name'])
  c.call('block-embed-query',space_id=s,object_id=page,query_object_id=qid,block_id=block_id);refreshed=c.call('query-inspect',space_id=s,object_id=page,block_id=block_id)
  check('explicit_embed_refresh_copies_presentation',refreshed['views'][0]['name']=='New source presentation')
  c.call('update-type',space_id=s,type_id=b['id'],name=prefix+' beta renamed');type_after=c.call('get-type-compact',space_id=s,type_id=b['id'],include_icon=True)['type']
  check('type_name_update_preserves_icon',type_after.get('icon')==b.get('icon'),icon=type_after.get('icon'))
  extra=prop('new column','text')
  type_current=c.call('get-type-compact',space_id=s,type_id=b['id'],include_properties=True,max_properties=100)['type']
  existing=[{'key':key} for key in type_current['properties']]
  c.call('update-type',space_id=s,type_id=b['id'],properties=existing+[{'key':extra['key']}])
  old_view=c.call('query-inspect',space_id=s,object_id=qid)['views'][0]
  exposed=any(r.get('api_property_key',r['property_key'])==extra['key'] and r['visible'] for r in old_view['relations'])
  check('schema_change_does_not_implicitly_add_saved_view_column',not exposed)
  wanted=[{'property_key':r.get('api_property_key',r['property_key']),'visible':r['visible'],'width':r.get('width',200)} for r in old_view['relations']]+[{'property_key':extra['key'],'visible':True,'width':190}]
  c.call('query-view-update',space_id=s,object_id=qid,view_id=vid,relations=wanted)
  added_view=c.call('query-inspect',space_id=s,object_id=qid)['views'][0]
  check('explicit_new_column_is_stored_visible',any(r.get('api_property_key',r['property_key'])==extra['key'] and r['visible'] and r['width']==190 for r in added_view['relations']))
  qicon=read(qid).get('icon');check('view_update_preserves_query_object_icon',qicon=={'format':'emoji','emoji':'📋'},icon=qicon)
  target=create(b,'backlink target');source=create(b,'backlink source');c.call('block-create',space_id=s,object_id=source,kind='link',linked_object_id=target)
  time.sleep(.5);c.call('delete-object',space_id=s,object_id=source);time.sleep(.5);back=read(target).get('properties',{}).get('backlinks',{}).get('value') or []
  check('archived_source_backlink_is_retained',source in back,raw_backlink_contains_archived_source=source in back)
  if args.fixture_file:
   with open(args.fixture_file,'w') as out:json.dump({'space_id':s,'query_id':qid,'source_type':b['id'],'old_type':a['id'],'owner_property':person_link,'type_alpha':a,'type_beta':b,'template_id':tid,'tracked_ids':tracked},out)
 finally:
  cleanup=[]
  if args.keep_fixture and args.fixture_file and not __import__('os').path.exists(args.fixture_file):
   with open(args.fixture_file,'w') as out:json.dump({'space_id':s,'tracked_ids':tracked},out)
  if not args.keep_fixture:
   for oid in reversed(tracked):
    try:c.call('delete-object',space_id=s,object_id=oid)
    except Exception as exc:cleanup.append({'id':oid,'error':str(exc)})
  c.close();print(json.dumps({'checks':checks,'tracked_count':len(tracked),'cleanup_errors':cleanup},indent=2))
 if args.require_pass and (cleanup or any(not x['passed'] for x in checks)):raise SystemExit(1)

if __name__=='__main__':run()
