// Structural fixtures only. Synthetic payloads never reach a decoder.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const code = fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/preview-image.js"), "utf8");
const policy = vm.runInNewContext(code + "\nPreviewImage", { Uint8Array });
const { inspect } = policy;
const join = (...args) => Buffer.concat(args.map(a => Buffer.isBuffer(a) ? a : Buffer.from(a)));
const be = n => [n >>> 24, n >>> 16, n >>> 8, n];
const le = n => be(n).reverse();
const u16 = n => [n >> 8, n];
const le16 = n => u16(n).reverse();
const u24 = n => le(n).slice(0, 3);
const zero = n => Buffer.alloc(n);
const MiB = 1024 * 1024;
const jpg = "image/jpeg", png = "image/png", gif = "image/gif", webp = "image/webp";
function reject(input, type, reason, small = false) {
	assert.throws(() => inspect(input, type, small), e =>
		e instanceof policy.Failure && (!reason || e.code === reason), type + " " + reason);
}
function segment(marker, data) {
	return join([255, marker], u16(data.length + 2), data);
}
function jpeg(marker = 0xc0, metadata = zero(0), w = 3, h = 2) {
	return join([255, 216], metadata, segment(marker, [8, ...u16(h), ...u16(w), 1, 1, 17, 0]),
		segment(0xda, [1, 1, 0, 0, 63, 0]), [1, 255, 217]);
}
const exif = segment(0xe1, join("Exif\0\0II", [42,0,8,0,0,0,1,0,18,1,3,0,1,0,0,0,6,0,0,0,0,0,0,0]));
function metadata(length) {
	const chunks = [];
	while (length) {
		const n = Math.min(64000, length);
		chunks.push(segment(0xfe, zero(n - 4)));
		length -= n;
	}
	return join(...chunks);
}
const sig = [137,80,78,71,13,10,26,10];
const chunk = (tag, body = []) => join(be(body.length), tag, body, zero(4));
const ihdr = (w, h) => chunk("IHDR", [...be(w), ...be(h), 8, 6, 0, 0, 0]);
const end = chunk("IEND");
const data = chunk("IDAT", [1]);
function picture(w = 3, h = 2, length = 1) {
	return join(sig, ihdr(w,h), chunk("IDAT", zero(length)), end);
}
const actl = n => chunk("acTL", [...be(n), ...be(0)]);
const frame = (i,w,h,x=0,y=0) => chunk("fcTL", [...be(i), ...be(w), ...be(h), ...be(x), ...be(y), 0,1,0,10,0,0]);
const fd = i => chunk("fdAT", [...be(i), 1]);
function animation(w=3,h=2,x=0,seq=1) {
	return join(sig, ihdr(w,h), actl(2), frame(0,w,h), data, frame(seq,1,1,x), fd(2), end);
}
function gifFile(n = 1, w = 3, h = 2, x = 0, version = "89a") {
	const descriptor = join([44], le16(x), le16(0), le16(1), le16(1), [0,2,2,68,1,0]);
	return join("GIF",version,le16(w),le16(h),[128,0,0],zero(6),...Array(n).fill(descriptor),[59]);
}
const riffChunk = (name, b) => join(name, le(b.length), b, zero(b.length % 2));
function riff(...chunks) {
	const body = join("WEBP", ...chunks);
	return join("RIFF", le(body.length), body);
}
const vp8 = (w,h) => riffChunk("VP8 ",[16,0,0,157,1,42,...le16(w),...le16(h),0]);
const lossless = (w,h) => riffChunk("VP8L",[47,...le((w-1) | ((h-1)<<14)),0]);
const extended = (flags,w,h) => riffChunk("VP8X",[flags,0,0,0,...u24(w-1),...u24(h-1)]);
const anim = riffChunk("ANIM",zero(6));
const anmf = (x=0,body=lossless(1,1)) =>
	riffChunk("ANMF",join(u24(x),u24(0),zero(6),[20,0,0,0],body));

for (const [label,mime,bytes,frames] of [
	["JPEG baseline",jpg,jpeg(),1], ["JPEG extended",jpg,jpeg(193),1],
	["JPEG progressive",jpg,jpeg(194),1], ["JPEG EXIF",jpg,jpeg(192,exif),1],
	["JPEG multiple large segments",jpg,jpeg(192,metadata(200000)),1],
	["PNG",png,picture(),1], ["APNG",png,animation(),2],
	["GIF87a",gif,gifFile(1,3,2,0,"87a"),1], ["GIF89a",gif,gifFile(2),2],
	["VP8",webp,riff(vp8(3,2)),1], ["VP8L",webp,riff(lossless(3,2)),1],
	["VP8X",webp,riff(extended(0,3,2),vp8(3,2)),1],
	["WebP animation",webp,riff(extended(2,3,2),anim,anmf(),anmf(1)),2],
]) {
	test(label + " including offset view and every short prefix", () => {
		const view = join([0,1,2],bytes,[4]).subarray(3,-1);
		const result = inspect(view,mime);
		assert.deepEqual([result.width,result.height,result.frames],[3,2,frames]);
		assert.ok(result.inspected <= 262144);
		for (let i=0;i<Math.min(128,bytes.length);i++) { reject(view.subarray(0,i),mime); }
		if (bytes.length > 128) { reject(bytes.subarray(0,-1),mime); }
	});
}

test("explicit MIME dispatch rejects active content, unsupported formats and mismatches", () => {
	for (const ext of ["svg+xml","bmp","tiff","x-icon","avif","heic","jpg","png+xml",""]) {
		assert.equal(policy.supports("image/"+ext),false);
		reject(picture(),"image/"+ext,"format");
	}
	for (const mime of [jpg,png,gif,webp]) {
		reject(Buffer.from("<svg xmlns='http://www.w3.org/2000/svg'/>"),mime,"mismatch");
		reject(Buffer.from("<html>not an image</html>"),mime,"mismatch");
		reject(mime===png ? jpeg() : picture(),mime,"mismatch");
	}
});

test("JPEG scan cap, segment lengths, duplicate/missing SOF and malformed scan", () => {
	const n=262144-jpeg().length+1;
	const info=inspect(jpeg(192,metadata(n)),jpg);
	assert.equal(info.inspected,262144);
	console.log("header bytes at boundary",info.inspected);
	reject(jpeg(192,metadata(n+1)),jpg,"headers");
	for (const bytes of [[255,216,255,225,0,1],[255,216,255,225,255,255],
		[255,216,255,218,0,2],[255,216,255,192,0,2]]) { reject(Buffer.from(bytes),jpg); }
	reject(jpeg(192,jpeg().subarray(2,15)),jpg);
	reject(jpeg(195),jpg);
	reject(jpeg(192,zero(0),0),jpg);
	reject(join([255,216],Buffer.alloc(262144,255)),jpg,"headers");
});

test("PNG lengths, invalid color depth, unknown critical chunks, APNG sequence and rectangles", () => {
	const bad=picture(); bad[24]=7;
	for (const bytes of [bad,join(sig,zero(4),"IDAT",zero(4)),join(sig,be(0xffffffff),"IHDR"),
		join(sig,ihdr(2,3),ihdr(3,2),data,end), join(sig,ihdr(2,3),end),
		animation(3,2,3),animation(3,2,0,2),join(sig,ihdr(3,2),actl(2),data,end),
		join(sig,ihdr(3,2),actl(1),frame(0,1,1),data,end)]) { reject(bytes,png); }
	const fallback=join(sig,ihdr(3,2),actl(1),data,frame(0,1,1),fd(1),end);
	assert.equal(inspect(fallback,png).frames,2);
	reject(join(sig,ihdr(3,2),...Array(22000).fill(chunk("tEXt")),data,end),png,"headers");
});

test("pixel/dimension limits are inclusive, reject before unsafe multiplication", () => {
	for (const small of [true,false]) {
		const h=small ? 512 : 1024;
		assert.equal(inspect(picture(16384,h),png,small).height,h);
		reject(picture(16384,h+1),png,"pixels",small);
		reject(picture(16385,1),png,"pixels",small);
		reject(picture(1,16385),png,"pixels",small);
		reject(picture(0xffffffff,0xffffffff),png,"pixels",small);
	}
	reject(picture(0,1),png,"invalid");
	reject(gifFile(1,1,0),gif,"invalid");
	reject(riff(vp8(0,1)),webp,"invalid");
	const exact=picture(3,2,16*MiB-picture().length+1);
	assert.equal(exact.length,16*MiB);
	assert.equal(inspect(exact,png).width,3);
	reject(join(exact,[0]),png,"size");
	console.log("encoded bytes at boundary",exact.length);
});

test("GIF sub-blocks, descriptors, trailer and bounded animation cost", () => {
	for (const bytes of [gifFile(0),gifFile(1,3,2,3),join(gifFile(),[0]),gifFile().subarray(0,-3)]) { reject(bytes,gif); }
	assert.equal(inspect(gifFile(128),gif).frames,128);
	reject(gifFile(129),gif,"animation");
	assert.equal(inspect(gifFile(4,4096,4096),gif).frames,4);
	reject(gifFile(5,4096,4096),gif,"animation");
	reject(join(sig,ihdr(4096,4096),actl(129),data,end),png,"animation");
});

test("WebP lengths, padding, keyframe, nested dimensions and frame boundaries", () => {
	const bad=riff(vp8(3,2)); bad[4]--;
	const key=vp8(3,2); key[11]=0;
	const long=lossless(3,2); long[4]=255;
	for (const bytes of [bad,riff(key),riff(long),riff(extended(0,2,3),vp8(2,4)),
		riff(extended(2,3,2),anim,anmf(2)),riff(extended(2,3,2),anim,anmf(0,vp8(2,1))),
		riff(extended(2,3,2),anim,anmf(0,anim)),riff(extended(2,3,2),anim),
		riff(riffChunk("VP8L",[47,0,0,0,0])),riff(extended(0,3,2))]) { reject(bytes,webp); }
	const frames=[extended(2,3,2),anim,anmf(),anmf()];
	const room=8*MiB-riff(...frames).length-8;
	const sized=n=>riff(...frames,riffChunk("XMP ",zero(n)));
	assert.equal(inspect(sized(room),webp).frames,2);
	reject(sized(room+2),webp,"animation");
	reject(riff(extended(2,4096,4096),anim,...Array(5).fill(anmf())),webp,"animation");
});

test("post-decode dimensions require EXIF orientation for transposition", () => {
	const info=inspect(jpeg(192,exif),jpg);
	policy.verifyDecoded(info,2,3,false);
	policy.verifyDecoded(info,3,2,false);
	for (const [width,height] of [[0,0],[NaN,1],[1,Infinity],[2,4],[1,16385],[4096,4096]]) {
		assert.throws(()=>policy.verifyDecoded(info,width,height,true),policy.Failure);
	}
	assert.throws(()=>policy.verifyDecoded(inspect(jpeg(),jpg),2,3,false),{code:"dimensions"});
});

test("deterministic malformed corpus terminates with typed failures or bounded metadata", { timeout: 5000 }, () => {
	let seed=0x5ca8cb4b, failed=0, accepted=0;
	const next=()=> (seed=(Math.imul(seed,1664525)+1013904223)>>>0);
	const bases=[[jpg,jpeg(192,exif)],[png,animation()],[gif,gifFile(3)],[webp,riff(extended(2,3,2),anim,anmf())]];
	for (let n=0;n<8192;n++) {
		const [mime,base]=bases[n%4];
		const bytes=Buffer.from(base);
		for (let i=0;i<1+n%5;i++) { bytes[next()%bytes.length]^=1+(next()%255); }
		try {
			const info=inspect(n%3===0 ? bytes.subarray(0,next()%bytes.length) : bytes,mime);
			assert.ok(info.inspected<=262144 && info.width*info.height<=16777216 && info.frames<=128);
			accepted++;
		} catch (error) {
			assert.ok(error instanceof policy.Failure);
			failed++;
		}
	}
	assert.ok(failed>6000 && accepted>0);
	console.log("seed 0x5ca8cb4b, bounded results",accepted,"controlled errors",failed);
});

test("APNG cannot append frame data to IDAT without a new control or omit fallback bytes", () => {
	reject(join(sig,ihdr(3,2),actl(1),frame(0,3,2),data,fd(1),end),png);
	reject(join(sig,ihdr(3,2),actl(1),chunk("IDAT"),frame(0,1,1),fd(1),end),png);
});

test("animation size boundary and excess by one byte (APNG)", () => {
	const padded = size => join(sig,ihdr(3,2),actl(2),frame(0,3,2),
		chunk("IDAT",zero(size-animation().length+1)),frame(1,1,1),fd(2),end);
	assert.equal(inspect(padded(8*MiB),png).frames,2);
	reject(padded(8*MiB+1),png,"animation");
});

test("WebP animation cannot hide oversized frame data behind a small canvas", () => {
	reject(riff(extended(2,3,2),anim,anmf(1,lossless(16384,16384))),webp);
	reject(riff(extended(2,3,2),anim,anmf(0,riffChunk("VP8L",[47,0,0,0,224,1]))),webp);
});

const scan = jpeg().subarray(0,-2);
const eoi = [255,217];
const sof = jpeg(192,zero(0),4,2).subarray(2,15);
const sos = jpeg().subarray(15,25);
const normalExif = Buffer.from(exif);
normalExif[normalExif.length-8] = 1;
const duplicateTag = segment(0xe1, join(exif.subarray(4,18),[2,0],
	exif.subarray(20,-4),normalExif.subarray(20,-4),zero(4)));

for (const [name,bytes] of [
	["second SOF",join(scan,sof,eoi)],
	["unsupported SOF",join(scan,jpeg(195).subarray(2,15),eoi)],
	["DNL",join(scan,segment(0xdc,[0,3]),eoi)],
	["early EOI",join(jpeg(),eoi)],
	["truncated DHT",join(scan,[255,196,0,20],eoi)],
	["empty second scan",join(scan,sos,eoi)],
	["undeclared restart",join(scan,[255,208,2],eoi)],
	["duplicate EXIF",jpeg(192,join(normalExif,exif))],
	["duplicate orientation",jpeg(192,duplicateTag)],
]) {
	test("R01 JPEG rejects " + name, () => reject(bytes,jpg,"invalid"));
}

test("R01 sequential delimiter scan accepts stuffing, fill, restarts and multiple scans", () => {
	const first = jpeg(194,segment(221,[0,1])).subarray(0,-2);
	const bytes = join(first,[255,0,217,255,255,208,1,255,209,1],sos,[255,0],eoi);
	assert.equal(inspect(bytes,jpg).width,3);
	reject(join(first,[255,209,1],eoi),jpg);
	reject(join(first,[255,208],eoi),jpg);
	reject(join(first,[255]),jpg);
	reject(jpeg(192,zero(0),2,0),jpg);
	const short = segment(225,exif.subarray(4,-4));
	assert.equal(inspect(jpeg(192,short),jpg).swapped,false);
});

test("R03 JPEG counts structural bytes across entropy spans and bounds marker runs", () => {
	const bytes = join(scan,zero(MiB),eoi);
	assert.equal(inspect(bytes,jpg).inspected,jpeg().length-1);
	reject(join(scan,zero(MiB),metadata(262144),sos,[1],eoi),jpg,"headers");
	reject(join(scan,Buffer.alloc(262144,255),eoi),jpg,"headers");
});

const gce = [33,249,4,0,0,0,0,0];
const withExtension = (...blocks) => join(gifFile().subarray(0,19),...blocks,gifFile().subarray(19));
const plte = chunk("PLTE",[0,0,0]);
const indexed = chunk("IHDR",[...be(3),...be(2),1,3,0,0,0]);
const alpha = bytes => riff(extended(16,3,2),riffChunk("ALPH",bytes),vp8(3,2));
for (const [name,type,bytes] of [
	["duplicate GIF control",gif,withExtension(gce,gce)],
	["dangling GIF control",gif,join(gifFile().subarray(0,-1),gce,[59])],
	["reserved GIF disposal",gif,withExtension([33,249,4,16,0,0,0,0])],
	["duplicate PNG palette",png,join(sig,ihdr(3,2),plte,plte,data,end)],
	["late APNG palette",png,join(sig,ihdr(3,2),actl(1),frame(0,3,2),data,plte,end)],
	["missing indexed palette",png,join(sig,indexed,data,end)],
	["invalid indexed palette size",png,join(sig,indexed,chunk("PLTE",zero(9)),data,end)],
	["invalid WebP alpha flags",webp,alpha([255,0])],
	["truncated uncompressed alpha",webp,alpha([0,1])],
	["duplicate WebP EXIF",webp,riff(extended(8,3,2),vp8(3,2),
		riffChunk("EXIF",normalExif.subarray(10)),riffChunk("EXIF",exif.subarray(10)))],
]) {
	test("R02 rejects " + name, () => reject(bytes,type,"invalid"));
}

test("R02 frame accounting across opaque data, APNG fallback, GIF extensions and WebP padding", () => {
	assert.equal(inspect(withExtension(gce,[33,254,3,44,59,44,0]),gif).frames,1);
	reject(withExtension([33,254,255]),gif);
	assert.equal(inspect(join(sig,indexed,plte,data,end),png).frames,1);
	const fallback = n => join(sig,ihdr(4096,4096),actl(n),data,
		...Array.from({length:n},(_,i)=>join(frame(2*i,1,1),fd(2*i+1))),end);
	assert.equal(inspect(fallback(3),png).frames,4);
	reject(fallback(4),png,"animation");
	reject(join(sig,ihdr(3,2),actl(1),actl(1),data,frame(0,1,1),fd(1),end),png);
	reject(join(sig,ihdr(3,2),actl(1),data,frame(0,1,1),fd(2),end),png);
	assert.equal(inspect(alpha(zero(7)),webp).width,3);
	const padded = vp8(1,1);
	padded[padded.length-1]=1;
	for (const bad of [riff(extended(0,3,2),anim,anmf()),riff(extended(2,3,2),anim,anim,anmf()),
		riff(extended(2,3,2),anim,anmf(0,padded)),riff(extended(2,3,2),anim,anmf(0,join(vp8(1,1),lossless(1,1)))),
		riff(extended(2,3,2),anim,anmf(0,lossless(2,1)))]) { reject(bad,webp); }
});

test("R01 SOS must reference unique declared frame components", () => {
	const unknown = jpeg();
	unknown[20] = 2;
	reject(unknown,jpg);
	const rgb = segment(192,[8,0,2,0,3,3,1,17,0,2,17,0,3,17,0]);
	const repeated = segment(218,[2,1,0,1,0,0,63,0]);
	reject(join([255,216],rgb,repeated,[1],eoi),jpg);
	rgb[13] = 1;
	reject(join([255,216],rgb,sos,[1],eoi),jpg);
});
