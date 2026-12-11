// Deterministic shipped-app tests. Native-browser/SQL evidence is separate.
const {test}=require("node:test");
const assert=require("node:assert/strict");
const fs=require("node:fs"),vm=require("node:vm"),path=require("node:path");
const app=fs.readFileSync(path.join(__dirname,"../../internal/web/static/js/app.js"),"utf8");
const transfers=fs.readFileSync(path.join(__dirname,"../../internal/web/static/js/transfers.js"),"utf8");
const fileID="00000000-0000-0000-0000-000000000001";
function deferred(){return Promise.withResolvers();}
function ui(){
    let value={epoch:"one",access:"private-access",refresh:"private-refresh"};
    const clicks=[],events=new Map();
    const status={textContent:"",hidden:true,classList:{toggle(){},add(){}}},announcement={textContent:""};
    const session={read:()=>value,refresh:async()=>{value={...value,access:"new-access"};return value;}};
    const location={origin:"http://b8.test",pathname:"/",replace(path){this.pathname=path;}};
    class BrowserRequest extends Request{
        constructor(input,options){super(typeof input==='string'?new URL(input,location.origin):input,options);}
        clone(){throw new Error("eager Request.clone forbidden");}
    }
    const context=vm.createContext({
        CloudSession:{create:()=>session},
        window:{location,addEventListener:(type,fn)=>events.set(type,fn)},
        document:{addEventListener(){},getElementById:id=>({status,"status-announcement":announcement})[id]??null,querySelector:()=>null,
            body:{appendChild(){}},createElement:()=>({click(){clicks.push(this.href)},remove(){}})},
        location,Request:BrowserRequest,Response,Headers,URL,URLSearchParams,FormData,Blob,File,AbortController,DOMException,Uint8Array,
        setTimeout:()=>1,clearTimeout(){},
    });
    vm.runInContext(app,context);
    return {context,session,clicks,status,announcement,setSession(v){value=v},getSession:()=>value,
        storageChange(){events.get('storage')({key:'gce.session.epoch'})}};
}

test("upload speed accumulates across short confirmed parts and ignores response wait", async () => {
    const {context} = ui();
    const rates = [];
    let clock = 0;
    let responseStatus = 200;
    context.performance = {now: () => clock};
    context.XMLHttpRequest = class {
        upload = {};
        open() {}
        setRequestHeader() {}
        send(part) {
            clock += 100;
            this.upload.onprogress({loaded: part.size * 2 / 3});
            clock += 50;
            this.upload.onload();
            clock += 1000;
            this.status = responseStatus;
            this.response = {};
            this.onload();
        }
    };
    vm.runInContext(transfers, context);
    context.updateTransfer = transfer => rates.push(transfer.rate);

    const send = measurement => context.putUploadPart("/parts/0", {size: 150000}, "access",
        new AbortController().signal, {remote: {part_timeout_ms: 5000}}, measurement);
    const measurement = {bytes: 0, duration: 0};
    await send(measurement);
    await send(measurement);
    assert.deepEqual(rates.splice(0), [0, 0, 0, 1000000]);
    responseStatus = 503;
    await send(measurement);
    assert.deepEqual(measurement, {bytes: 300000, duration: 300});
    rates.length = 0;

    responseStatus = 200;
    await send({bytes: 0, duration: 0}); // A resumed run starts with no samples.
    assert.deepEqual(rates, [0, 0]);
});

test("native download obtains one scoped URL without reading a file Blob",async()=>{
    const h=ui();let calls=0;
    h.context.fetch=async req=>{
        calls++;assert.equal(req.method,'POST');assert.match(req.url,/download-ticket$/);
        assert.equal(req.headers.get('Authorization'),'Bearer private-access');
        const response=Response.json({url:`/dl/${fileID}/${'A'.repeat(43)}`});
        response.blob=()=>{throw Error('Blob forbidden')};return response;
    };
    await h.context.downloadFile({id:fileID,name:'large.bin'});
    assert.equal(calls,1);assert.equal(h.clicks.length,1);
    assert.ok(!h.clicks[0].includes('private-access')&&!h.clicks[0].includes('private-refresh'));
    assert.match(h.clicks[0],/\/dl\//);
});

test("logout during ticket issuance cannot start a late native download",async()=>{
    const h=ui(),entered=deferred(),reply=deferred();
    h.context.fetch=async()=>{entered.resolve();return reply.promise};
    const pending=h.context.downloadFile({id:fileID,name:'large.bin'});
    await entered.promise;
    h.setSession(null);h.storageChange();
    reply.resolve(Response.json({url:`/dl/${fileID}/${'A'.repeat(43)}`}));
    await pending;assert.equal(h.clicks.length,0);
});

test("closing PDF preview destroys only its task, not an independent native download",async()=>{
    const h=ui(),entered=deferred(),reply=deferred();let ticketSignal,destroyed=0,requests=0;
    const get=h.context.document.getElementById;
    const attributes = new Map();
    const dialog = { hidden: false, setAttribute(name, value) { attributes.set(name, value); } };
    h.context.document.getElementById=id=>id==='preview-modal'?dialog:get(id);
    h.context.document.body.classList={remove(){}};
    h.context.previewTask={destroyed:false,destroy(){this.destroyed=true;destroyed++;return Promise.resolve();}};
    vm.runInContext('previewRequest=new AbortController();activeTransfers.add(previewRequest);pdfLoadingTask=previewTask;pdfDoc={};',h.context);
    h.context.fetch=async request=>{requests++;ticketSignal=request.signal;entered.resolve();return reply.promise;};
    const pending=h.context.downloadFile({id:fileID,name:'preview.pdf'});
    await entered.promise;
    h.context.closePreview();
    assert.equal(dialog.inert, true);
    assert.equal(attributes.get("aria-hidden"), "true");
    assert.equal(destroyed,1);
    assert.equal(ticketSignal.aborted,false);
    reply.resolve(Response.json({url:`/dl/${fileID}/${'A'.repeat(43)}`}));
    await pending;
    assert.equal(requests,1);assert.equal(h.clicks.length,1);
    assert.equal(vm.runInContext('pdfDoc===null && pdfLoadingTask===null && previewRequest===null',h.context),true);
});

test("foreign/JWT download URLs are rejected without leaking their value",async()=>{
    for(const url of ['https://foreign.test/private-access',`/dl/${fileID}/private-access.jwt.signature`,
        `http://private-access@b8.test/dl/${fileID}/${'A'.repeat(43)}`]){
        const h=ui();h.context.fetch=async()=>Response.json({url});
        await h.context.downloadFile({id:fileID,name:'file'});
        assert.equal(h.clicks.length,0);assert.ok(!h.status.textContent.includes('private-access'));
        assert.equal(h.announcement.textContent,h.status.textContent);
    }
});

test("401 refresh rebuilds multipart from the File with correct bytes and boundary",async()=>{
    const h=ui(),source=new File(['multipart bytes\u0000end'],'upload.bin');
    const attempts=[];let built=0,refreshes=0;
    h.session.refresh=async()=>{refreshes++;const v={...h.getSession(),access:'new-access'};h.setSession(v);return v;};
    h.context.fetch=async req=>{
        const header=req.headers.get('Content-Type');assert.match(header,/^multipart\/form-data; boundary=/);
        const form=await req.formData(),file=form.get('file');
        attempts.push({auth:req.headers.get('Authorization'),name:file.name,bytes:await file.text()});
        return new Response('{}',{status:attempts.length===1?401:201});
    };
    const response=await h.context.fetchWithAuth('/api/v1/files',{method:'POST',bodyFactory:()=>{
        built++;const body=new FormData();body.append('file',source);return body;
    }});
    assert.equal(response.status,201);assert.equal(built,2);assert.equal(refreshes,1);
    assert.deepEqual(attempts,[{auth:'Bearer private-access',name:'upload.bin',bytes:'multipart bytes\u0000end'},
        {auth:'Bearer new-access',name:'upload.bin',bytes:'multipart bytes\u0000end'}]);
});

test("401 refresh works for known bodyless requests when Request.body is unavailable", async () => {
    const h = ui();
    h.context.Request = class extends h.context.Request { get body() { return undefined; } };
    const cases = [
        ["/api/v1/me", undefined],
        [new h.context.Request("/api/v1/files/content", {method: "HEAD"}), undefined],
        ["/api/v1/files/download-ticket", {method: "POST"}],
    ];
    for (const [input, init] of cases) {
        h.setSession({epoch: "one", access: "private-access"});
        const authorization = [];
        h.context.fetch = async request => {
            authorization.push(request.headers.get("Authorization"));
            return new Response("{}", {status: authorization.length === 1 ? 401 : 200});
        };
        assert.equal((await h.context.fetchWithAuth(input, init)).status, 200);
        assert.deepEqual(authorization, ["Bearer private-access", "Bearer new-access"]);
    }

    h.setSession({epoch: "one", access: "private-access"});
    let attempts = 0;
    h.context.fetch = async () => { attempts++; return new Response("{}", {status: 401}); };
    const body = new ReadableStream({start(controller) { controller.close(); }});
    const upload = new h.context.Request("/api/v1/files", {method: "POST", body, duplex: "half"});
    assert.equal((await h.context.fetchWithAuth(upload)).status, 401);
    assert.equal(attempts, 1);
    assert.equal(h.getSession().access, "private-access");
});

test("unknown upload outcome is never automatically submitted again",async()=>{
    const h=ui();let writes=0,refreshes=0;
    h.session.refresh=async()=>{refreshes++;};
    h.context.fetch=async req=>{await req.formData();writes++;throw new TypeError('connection lost after server write');};
    await assert.rejects(h.context.fetchWithAuth('/api/v1/files',{method:'POST',bodyFactory:()=>{
        const body=new FormData();body.append('file',new File(['x'],'x'));return body;
    }}),/connection lost/);
    assert.equal(writes,1);assert.equal(refreshes,0);
});

test("cancel while refresh waits prevents a second upload but does not corrupt rotation",async()=>{
    const h=ui(),entered=deferred(),refresh=deferred(),controller=new AbortController();let calls=0;
    h.context.fetch=async()=>{calls++;return new Response('{}',{status:401});};
    h.session.refresh=()=>{entered.resolve();return refresh.promise};
    const pending=h.context.fetchWithAuth('/api/v1/files',{method:'POST',body:'{}',signal:controller.signal});
    await entered.promise;controller.abort();
    await assert.rejects(pending,{name:'AbortError'});
    refresh.resolve({...h.getSession(),access:'late-token'});await Promise.resolve();
    assert.equal(calls,1);
});

test("account switch while refreshing cannot replay the previous account's request",async()=>{
    const h=ui(),entered=deferred(),refresh=deferred();let calls=0;
    h.context.fetch=async()=>{calls++;return new Response('{}',{status:401})};
    h.session.refresh=()=>{entered.resolve();return refresh.promise};
    const pending=h.context.fetchWithAuth('/api/v1/files',{method:'POST',body:'{}'});
    await entered.promise;h.setSession({epoch:'two',access:'other-account'});
    refresh.resolve({epoch:'one',access:'late-token'});
    assert.equal((await pending).status,401);assert.equal(calls,1);
});

test("bounded preview cancels excess data and releases its reader",async()=>{
    const h=ui();let cancelled=false;
    const stream=new ReadableStream({start(c){c.enqueue(new Uint8Array(4));},cancel(){cancelled=true;}});
    await assert.rejects(h.context.readPreviewBytes(new Response(stream),3,new AbortController().signal),/size limit/);
    assert.equal(cancelled,true);assert.equal(stream.locked,false);
    const controller=new AbortController();controller.abort();
    const aborted=new ReadableStream({cancel(){cancelled=true}});
    await assert.rejects(h.context.readPreviewBytes(new Response(aborted),3,controller.signal),{name:'AbortError'});
    assert.equal(aborted.locked,false);
});

test("PDF accepts exact 206 and rejects 200, 416, bad Content-Range and truncation",async()=>{
    for(const [status,range,body,ok] of [
        [206,'bytes 0-3/4','pdf!',true],[200,null,'pdf!',false],
        [416,null,'',false],[206,'bytes 0-3/5','pdf!',false],[206,'bytes 0-3/4','pd',false],
    ]){
        const h=ui();h.context.fetch=async req=>{
            assert.equal(req.headers.get('Range'),'bytes=0-3');
            return new Response(body,{status,headers:range?{'Content-Range':range}:{}});
        };
        const pending=h.context.pdfRange({id:fileID,size:4},0,4,new AbortController(),'one');
        if(ok){assert.equal(Buffer.from(await pending).toString(),'pdf!');}
        else{await assert.rejects(pending);}
    }
});

 test("oversize PDF is rejected before module/network work",async()=>{
    const h=ui();let calls=0;h.context.getPDFJS=async()=>{calls++;throw Error('must not load')};
    await assert.rejects(h.context.loadPDF({id:fileID,size:32*1024*1024+1},new AbortController()),/too large/);
    assert.equal(calls,0);
    h.context.checkPreviewSize({size:16*1024*1024},16*1024*1024);
    assert.throws(()=>h.context.checkPreviewSize({size:16*1024*1024+1},16*1024*1024),/too large/);
});
