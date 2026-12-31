// STFix v31 merge MASK: same tests as STFixMerge.hlsl (copy of it), outputs per pixel the transmittance the merge
// dithered with (resolve reads this instead of re-deriving it from the behind copy, which changes per merge).
// STFix merge pass (fullscreen). Front = re-drawn dress shaded normally (fakes), Behind = G-buffer copy taken
// before the dress outline draw. Writes G-buffer only where the dress front is semi-transparent (0 < R < 1).
Texture2D<float4> F0 : register(t100);
Texture2D<float4> F1 : register(t101);
Texture2D<float4> F2 : register(t102);
Texture2D<float4> F3 : register(t103);
Texture2D<float4> F4 : register(t104);
Texture2D<float4> F5 : register(t105);
Texture2D<float4> FD : register(t106);
Texture2D<float4> FR : register(t107);
Texture2D<float4> B0 : register(t108);
Texture2D<float4> B1 : register(t109);
Texture2D<float4> B2 : register(t110);
Texture2D<float4> B3 : register(t111);
Texture2D<float4> BD : register(t114);
Texture1D<float4> IniParams : register(t120);
Texture2D<float4> FT : register(t119);   // v31: capture generation tag of the front surface ((gen+1)/255)
// v25: layer 2 (the nearest semi surface behind the front layer)
Texture2D<float4> GR : register(t118);
Texture2D<float4> G0 : register(t121);
Texture2D<float4> G1 : register(t122);
Texture2D<float4> G2 : register(t123);
Texture2D<float4> G3 : register(t124);
Texture2D<float4> G4 : register(t125);
Texture2D<float4> G5 : register(t126);
Texture2D<float4> GD : register(t127);

#ifdef VERTEX_SHADER
void main(uint id : SV_VertexID, out float4 pos : SV_Position0)
{
    float2 uv = float2((id << 1) & 2, id & 2);
    pos = float4(uv * float2(2, -2) + float2(-1, 1), 0, 1);
}
#endif

#ifdef PIXEL_SHADER
void main(float4 pos : SV_Position0, out float o0 : SV_Target0)
{
    int3 p = int3(pos.xy, 0);
    // v31: one merge per character (at that character's first outline draw). Only pixels captured since the last
    // merge (tag == current generation) are ours; the others were merged already (or belong to a later character).
    if (abs(FT.Load(p).x * 255.0 - (IniParams[167].x + 1)) > 0.5) discard;
    float fd = FD.Load(p).x;              // reversed-Z: 0 = nothing drawn
    if (fd <= 0) { o0 = 0; return; }
    float r = FR.Load(p).x;               // trmap R of the front-most dress surface
    if (r >= 0.998) { o0 = 0; return; }              // fully cut: keep behind
    float bdz = BD.Load(p).x;
    // v13: r ~ 0 but the main pass still cut the pixel (it samples the trmap bilinear, FR is point-sampled -> at the
    // edge of a gradient the game sees R > 0 where FR = 0). Those "holes" were left showing what was behind, and the
    // outline hull drawn later filled them -> thin dotted ring at the mask border. Fill them with the front surface.
    if (r <= 0.002 && bdz >= fd - 0.000001) { o0 = 0; return; }   // opaque and the main pass already drew it
    float bd = BD.Load(p).x;              // real scene depth (semi pixels were discarded -> behind depth)
    if (bd > fd + 0.00001) {              // something is in front of the dress here...
        // v9: ...unless it is a character OUTLINE pixel (zero normal) only slightly in front: the outline hull of the
        // body hugging the skin under the frill. Treating it as an occluder left a broken/dotted outline along the
        // skin silhouette. Now the frill is drawn over it and the outline shows through by R like the skin.
        float3 bn = B0.Load(p).xyz;
        bool outlinePx = all(abs(bn - 0.5) < 0.002);
        if (!(outlinePx && bd < fd * 1.05)) { o0 = 0; return; }
    }
    float mode = IniParams[164].x;        // 1 = front only, 2 = blend, 3 = blend + dither over background
    // v4: blending G-buffers only makes sense when the thing behind is also a character (toon-lit, id 1..12 in o3).
    // Environment (o3 = 13 or 0) / empty sky (sky is drawn later) would be lit wrong -> no G-buffer blend there.
    float bid = B3.Load(p).x * 255.0;
    // v10: material id alone is not enough - distant trees/foliage use id 1 too (stencil 137, o2.a ~0.2, o1.a 1).
    // Characters write o2.a = 0 (FA 225150: stencil 133 o2.a = 0 everywhere).
    // v11: trees (stencil 136, FA 231309) have id 2 and o2.a 3/255 too -> also require the character o1.a value
    // (character glow channel: 57..79/255 in every FA so far; trees/env 0..1 or 255).
    float b1a = B1.Load(p).w;
    bool behindChar = (bid > 0.5 && bid < 12.5) && (B2.Load(p).w < 0.06) && (b1a > 0.15 && b1a < 0.45);
    // v25: layer 2 present here? (semi, behind the front layer, in front of what the game drew behind)
    float d2 = GD.Load(p).x;
    float r2 = GR.Load(p).x;
    bool L2 = (d2 > 0) && (d2 < fd) && (d2 > bd + 0.00001) && (r2 > 0.002) && (r2 < 0.998);
    uint2 q = uint2(pos.xy) & 3;
    const float bayer[16] = {0,8,2,10, 12,4,14,6, 3,11,1,9, 15,7,13,5};
    float th = (bayer[q.y * 4 + q.x] + 0.5) / 16.0;
    float re = 0;                          // transmittance the merge dithered with (0 = not dithered)
    if (!L2) {
        if (mode >= 3 && !behindChar) re = r;
    } else {
        if (!(mode >= 2 && behindChar) && mode >= 3) re = r * r2;
    }
    o0 = re;
                          // v2: front dress depth -> later draws behind it are hidden
}
#endif
