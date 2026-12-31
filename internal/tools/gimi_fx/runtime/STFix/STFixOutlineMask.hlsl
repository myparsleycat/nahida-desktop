#define MASK_PASS
// STFix outline composite (v17). The outline of an STFix part is drawn by STFix itself into fake targets (O0..O5,
// depth OD) with the game's outline shaders, then written into the real G-buffer here, faded by the transparency
// of the part next to it (R = max FR in a 5x5 window; the outline hull lies just outside the surface).
//   R ~ 0               -> outline as usual (opaque)
//   behind = character  -> G-buffer blend lerp(outline, current, R) (like the semi part itself)
//   behind = background -> mode 3: screen-door by R (+ mask pass for the lit-scene resolve), mode 1/2: opaque
// MASK_PASS: writes R into the outline mask (only background-behind pixels in mode 3) for STFixResolve.hlsl.
Texture2D<float4> O0 : register(t100);
Texture2D<float4> O1 : register(t101);
Texture2D<float4> O2 : register(t102);
Texture2D<float4> O3 : register(t103);
Texture2D<float4> O4 : register(t104);
Texture2D<float4> O5 : register(t105);
Texture2D<float4> OD : register(t106);
Texture2D<float4> FR : register(t107);
Texture2D<float4> C0 : register(t108);
Texture2D<float4> C1 : register(t109);
Texture2D<float4> C2 : register(t110);
Texture2D<float4> C3 : register(t111);
Texture2D<float4> C4 : register(t112);
Texture2D<float4> C5 : register(t113);
Texture2D<float4> FD : register(t115);
Texture2D<float4> OS : register(t117);   // v23: trmap R of the outline hull itself (STFixRO.hlsl)
Texture1D<float4> IniParams : register(t120);

#ifdef VERTEX_SHADER
void main(uint id : SV_VertexID, out float4 pos : SV_Position0)
{
    float2 uv = float2((id << 1) & 2, id & 2);
    pos = float4(uv * float2(2, -2) + float2(-1, 1), 0, 1);
}
#endif

#ifdef PIXEL_SHADER
// v36: with 16 dither levels a transmittance below 1/32 opened no hole at all, so the transparency switched on abruptly
// at 3% (visible line on dark cloth). Every semi pixel now dithers with at least one hole (and one front pixel) per
// 4x4 block; the resolve still mixes by the TRUE transmittance, so it starts smoothly at 0.
float DitherR(float r) { return r > 0.002 ? clamp(r, 0.04, 0.96) : r; }

float OutlineR(int2 c)
{
    float r = 0;
    [unroll] for (int y = -2; y <= 2; y++)
    [unroll] for (int x = -2; x <= 2; x++) {
        int3 q = int3(c + int2(x, y), 0);
        if (FD.Load(q).x > 0) r = max(r, FR.Load(q).x);
    }
    return r;
}

bool BehindChar(int3 p)
{
    float bid = C3.Load(p).x * 255.0;
    float b1a = C1.Load(p).w;
    return (bid > 0.5 && bid < 12.5) && (C2.Load(p).w < 0.06) && (b1a > 0.15 && b1a < 0.45);
}

bool Dropped(int2 c, float r)
{
    uint2 m = uint2(c) & 3;
    const float bayer[16] = {0,8,2,10, 12,4,14,6, 3,11,1,9, 15,7,13,5};
    return (bayer[m.y * 4 + m.x] + 0.5) / 16.0 < DitherR(r);
}

#ifdef MASK_PASS
void main(float4 pos : SV_Position0, out float o0 : SV_Target0)
{
    int3 p = int3(pos.xy, 0);
    float4 a = O0.Load(p);
    if (all(a.xyz == 0)) discard;                 // no outline here
    float mode = IniParams[164].x;
    float r = OS.Load(p).x;                       // the outline's own R (0 = opaque part's outline)
    if (mode < 3 || r <= 0.002 || BehindChar(p)) discard;
    o0 = min(r, 0.997);
}
#else
void main(float4 pos : SV_Position0,
          out float4 o0 : SV_Target0, out float4 o1 : SV_Target1, out float4 o2 : SV_Target2,
          out float o3 : SV_Target3, out float o4 : SV_Target4, out float o5 : SV_Target5,
          out float oDepth : SV_Depth)
{
    int3 p = int3(pos.xy, 0);
    float4 a = O0.Load(p);
    if (all(a.xyz == 0)) discard;                 // no outline here
    float mode = IniParams[164].x;
    // v23: fade by the outline hull's own trmap R (what TexFx tests). R ~ 1 = fully cut (keep what is behind).
    float r = (mode >= 2) ? OS.Load(p).x : 0;
    if (r >= 0.998) discard;
    float t = 0;
    if (r > 0.002) {
        if (BehindChar(p)) t = r;
        else if (mode >= 3 && Dropped(p.xy, r)) discard;   // keep the real background here
    }
    o0 = lerp(a, C0.Load(p), t);
    o1 = lerp(O1.Load(p), C1.Load(p), t);
    o2 = lerp(O2.Load(p), C2.Load(p), t);
    o3 = O3.Load(p).x;
    o4 = lerp(O4.Load(p).x, C4.Load(p).x, t);
    o5 = O5.Load(p).x;
    oDepth = OD.Load(p).x;
}
#endif
#endif
