// STFix resolve pass (mode 3), runs on the lit HDR scene right after lighting (before the first post-process
// read). Where the merge pass dithered the semi part over background/environment, average the lit colors in a
// 4x4 window (only pixels of the same region) -> real transparency with both sides lit correctly.
Texture2D<float4> FD : register(t106);
Texture2D<float4> B0 : register(t108);
Texture2D<float4> B1 : register(t109);
Texture2D<float4> B2 : register(t110);
Texture2D<float4> FR : register(t107);
Texture2D<float4> B3 : register(t111);
Texture2D<float4> LIT : register(t112);
Texture2D<float4> OM : register(t116);   // v17: outline mask (R of dithered outline pixels)
Texture2D<float4> BD : register(t114);
Texture1D<float4> IniParams : register(t120);
Texture2D<float4> GR : register(t118);   // v25: layer 2 R
Texture2D<float4> GD : register(t127);   // v25: layer 2 depth
Texture2D<float4> F1 : register(t101);   // v35: front layer base colour (every pixel, not dithered)
Texture2D<float4> G1 : register(t122);   // v35: layer 2 base colour
Texture2D<float4> DM : register(t113);   // v31: dither transmittance written by STFixMergeMask.hlsl (0 = not dithered)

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

bool InRegionSurface(int2 q)
{
    // v31: the merge records what it dithered (several merges per frame now: the behind copies change per merge,
    // so re-deriving it here from B was wrong for every character but the last one).
    float m = DM.Load(int3(q, 0)).x;
    return m > 0.002 && m < 0.998;
}

// v17: outline pixels dithered by STFixOutline.hlsl count too (their R is stored in the outline mask)
// returns R, or -1 = not in region; kind: 0 = semi surface, 1 = outline (only same-kind pixels are averaged together)
float RegionR(int2 q, out int kind)
{
    kind = 0;
    if (InRegionSurface(q)) return DM.Load(int3(q, 0)).x;
    kind = 1;
    float m = OM.Load(int3(q, 0)).x;
    return m > 0.002 ? m : -1;
}


bool Kept(int2 q, float r)
{
    // same test as STFixMerge.hlsl: true = merge wrote the front part here, false = discarded (real background)
    uint2 m = uint2(q) & 3;
    const float bayer[16] = {0,8,2,10, 12,4,14,6, 3,11,1,9, 15,7,13,5};
    return !((bayer[m.y * 4 + m.x] + 0.5) / 16.0 < DitherR(r));
}

// v35: the base colour STFixMerge.hlsl wrote (or would have written) for the front part at this pixel. Known at every
// pixel, also where the merge kept the background -> only the LIGHT has to be averaged, the pattern stays sharp.
float3 FrontBase(int2 q)
{
    int3 p = int3(q, 0);
    float3 a = F1.Load(p).rgb;
    float r = FR.Load(p).x;
    float re = DM.Load(p).x;
    if (abs(re - r) > 0.004) {            // dithered with r * r2 -> a second semi layer was mixed in
        float r2 = saturate(re / max(r, 0.004));
        a = lerp(a, G1.Load(p).rgb, saturate(r * (1 - r2) / max(1 - re, 0.0001)));
    }
    return a;
}

void main(float4 pos : SV_Position0, out float4 o0 : SV_Target0)
{
    // v8: average the front-part pixels and the background pixels SEPARATELY in a 5x5 window, then mix them by this
    // pixel's own R. Exact even near region edges / where R changes (v6 plain average left faint dots there).
    int2 c = int2(pos.xy);
    int kc, kq;
    float r = RegionR(c, kc);
    if (r < 0) discard;
    float3 sf = 0, sb = 0, sa = 0;
    float nf = 0, nb = 0;
    [unroll] for (int y = -2; y <= 2; y++)
    [unroll] for (int x = -2; x <= 2; x++) {
        int2 q = c + int2(x, y);
        float rq = RegionR(q, kq);
        if (rq < 0 || kq != kc) continue;
        float3 col = LIT.Load(int3(q, 0)).rgb;
        if (Kept(q, rq)) { sf += col; nf += 1; if (kc == 0) sa += FrontBase(q) + 0.02; } else { sb += col; nb += 1; }
    }
    float3 cc = LIT.Load(int3(c, 0)).rgb;
    float3 front = nf > 0 ? sf / nf : cc;
    // v35: average light x own base colour (v8-v34 averaged the finished colour -> 5x5 blur of thin lines and patterns)
    if (nf > 0 && kc == 0) front *= clamp((FrontBase(c) + 0.02) * nf / sa, 0.2, 5.0);
    float3 back  = nb > 0 ? sb / nb : cc;
    o0 = float4(lerp(front, back, r), 1);
}
#endif
